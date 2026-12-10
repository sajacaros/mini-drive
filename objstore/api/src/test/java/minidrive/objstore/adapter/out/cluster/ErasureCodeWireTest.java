package minidrive.objstore.adapter.out.cluster;

import static org.assertj.core.api.Assertions.assertThat;
import static org.springframework.test.web.client.match.MockRestRequestMatchers.header;
import static org.springframework.test.web.client.match.MockRestRequestMatchers.method;
import static org.springframework.test.web.client.match.MockRestRequestMatchers.requestTo;
import static org.springframework.test.web.client.response.MockRestResponseCreators.withStatus;
import static org.springframework.test.web.client.response.MockRestResponseCreators.withSuccess;

import java.io.ByteArrayInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.util.List;
import java.util.Optional;
import java.util.UUID;
import java.util.stream.Collectors;
import java.util.stream.IntStream;
import minidrive.objstore.domain.object.BlobId;
import minidrive.objstore.domain.object.Segment;
import org.junit.jupiter.api.Test;
import org.springframework.http.HttpMethod;
import org.springframework.http.HttpStatus;
import org.springframework.http.MediaType;
import org.springframework.test.web.client.MockRestServiceServer;
import org.springframework.web.client.RestClient;

/** 3-4: 그룹의 부호(k+m)가 배치 서비스 JSON 에서 데이터 노드 요청 헤더(X-Objstore-Code)까지 실리는지. */
class ErasureCodeWireTest {

    private static String membersJson(int n) {
        return IntStream.range(0, n)
                .mapToObj(i -> """
                        {"node_id":"dn%d","url":"http://dn%d","state":"in_sync","up":true,"suspect":false}""".formatted(i, i))
                .collect(Collectors.joining(",", "[", "]"));
    }

    private static List<String> urls(int n) {
        return IntStream.range(0, n).mapToObj(i -> "http://dn" + i).toList();
    }

    @Test
    void 클러스터_맵과_배정에서_그룹의_부호를_읽는다() {
        RestClient.Builder builder = RestClient.builder().baseUrl("http://placement");
        MockRestServiceServer server = MockRestServiceServer.bindTo(builder).build();
        server.expect(requestTo("http://placement/cluster")).andRespond(withSuccess("""
                {"groups":[
                  {"id":1,"scheme":"replica","writable":true,"members":%s},
                  {"id":5,"scheme":"ec","data_shards":4,"parity_shards":2,"writable":true,"members":%s},
                  {"id":6,"scheme":"ec","data_shards":8,"parity_shards":4,"writable":true,"members":%s},
                  {"id":7,"scheme":"ec","writable":true,"members":%s}],
                 "nodes":[]}""".formatted(membersJson(3), membersJson(6), membersJson(12), membersJson(6)),
                MediaType.APPLICATION_JSON));
        server.expect(requestTo("http://placement/assign?size=8388608")).andRespond(withSuccess("""
                {"group":6,"scheme":"ec","data_shards":8,"parity_shards":4,"primary":"http://dn0","replicas":[],"members":%s}"""
                .formatted(urls(12).stream().map(u -> "\"" + u + "\"").collect(Collectors.joining(",", "[", "]"))),
                MediaType.APPLICATION_JSON));
        PlacementClient placement = new PlacementClient(builder.build());

        ClusterMap map = placement.fetchMap();
        assertThat(map.group(1).orElseThrow().shardRoute()).isEmpty();
        assertThat(map.group(5).orElseThrow().shardRoute().orElseThrow().code()).isEqualTo("4+2");
        ClusterMap.ShardRoute wide = map.group(6).orElseThrow().shardRoute().orElseThrow();
        assertThat(wide.code()).isEqualTo("8+4");
        assertThat(wide.urls()).hasSize(12);
        assertThat(map.group(7).orElseThrow().code()).as("부호가 없는 옛 배치 서비스의 소거 코드 그룹은 4+2").isEqualTo("4+2");

        PlacementClient.Assignment assignment = placement.assign(8L << 20);
        assertThat(assignment.erasure()).isTrue();
        assertThat(assignment.code()).isEqualTo("8+4");
        assertThat(assignment.members()).hasSize(12);
        server.verify();
    }

    @Test
    void 데이터_노드_쓰기와_읽기에_부호와_조각_목록을_싣는다() throws IOException {
        RestClient.Builder builder = RestClient.builder();
        MockRestServiceServer server = MockRestServiceServer.bindTo(builder).build();
        String shards = String.join(",", urls(12));
        UUID id = UUID.randomUUID();
        server.expect(requestTo("http://dn0/blobs?group=6"))
                .andExpect(method(HttpMethod.PUT))
                .andExpect(header(DataNodeClient.CODE_HEADER, "8+4"))
                .andExpect(header(DataNodeClient.SHARDS_HEADER, shards))
                .andRespond(withStatus(HttpStatus.CREATED).contentType(MediaType.APPLICATION_JSON)
                        .body("{\"blob_id\":\"%s\",\"group\":6,\"size\":3,\"crc32c\":1}".formatted(id)));
        server.expect(requestTo("http://dn3/blobs/" + id))
                .andExpect(method(HttpMethod.GET))
                .andExpect(header(DataNodeClient.CODE_HEADER, "8+4"))
                .andExpect(header(DataNodeClient.SHARDS_HEADER, shards))
                .andExpect(header(DataNodeClient.UNAVAILABLE_HEADER, "2,9"))
                .andRespond(withStatus(HttpStatus.PARTIAL_CONTENT).body("abc")
                        .header(DataNodeClient.UNREACHABLE_HEADER, "http://dn2, http://dn9"));
        DataNodeClient nodes = new DataNodeClient(builder.build());

        var put = nodes.putPrimary(new PlacementClient.Assignment(6, "ec", 8, 4, "http://dn0", List.of(), urls(12)),
                new ByteArrayInputStream("abc".getBytes()), 3);
        BlobId written = put.id();
        assertThat(written).isEqualTo(new BlobId(6, id));
        assertThat(put.crc32c()).as("데이터 노드가 받은 바이트의 CRC32C").hasValue(1);
        DataNodeClient.Opened opened = nodes.open("http://dn3", Segment.wholeBlob(written, 3),
                Optional.of(new ClusterMap.ShardRoute("8+4", urls(12), List.of(2, 9))));
        assertThat(opened.unreachable()).as("코디네이터가 닿지 못한 조각 노드(3-7)").containsExactly("http://dn2", "http://dn9");
        try (InputStream in = opened.body()) {
            assertThat(new String(in.readAllBytes())).isEqualTo("abc");
        }
        server.verify();
    }

    @Test
    void 데이터_노드의_손상_답을_손상으로_읽는다() {
        RestClient.Builder builder = RestClient.builder();
        MockRestServiceServer server = MockRestServiceServer.bindTo(builder).build();
        UUID id = UUID.randomUUID();
        server.expect(requestTo("http://dn1/blobs/" + id)).andRespond(withStatus(HttpStatus.INTERNAL_SERVER_ERROR)
                .header(DataNodeClient.CORRUPT_HEADER, "1").contentType(MediaType.APPLICATION_JSON)
                .body("{\"error\":\"손상된 blob 이다\",\"code\":\"corrupt\"}"));
        server.expect(requestTo("http://dn2/blobs/" + id)).andRespond(withStatus(HttpStatus.INTERNAL_SERVER_ERROR));
        DataNodeClient nodes = new DataNodeClient(builder.build());
        Segment segment = Segment.wholeBlob(new BlobId(1, id), 3);

        org.assertj.core.api.Assertions.assertThatThrownBy(() -> nodes.open("http://dn1", segment, Optional.empty()))
                .isInstanceOfSatisfying(NodeUnavailableException.class, e -> assertThat(e.corrupt()).isTrue());
        org.assertj.core.api.Assertions.assertThatThrownBy(() -> nodes.open("http://dn2", segment, Optional.empty()))
                .isInstanceOfSatisfying(NodeUnavailableException.class, e -> assertThat(e.corrupt()).isFalse());
        server.verify();
    }
}
