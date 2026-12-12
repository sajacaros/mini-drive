package minidrive.objstore.adapter.out.cluster;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;
import static org.springframework.test.web.client.match.MockRestRequestMatchers.requestTo;
import static org.springframework.test.web.client.response.MockRestResponseCreators.withStatus;

import java.io.IOException;
import java.io.InputStream;
import java.util.List;
import org.junit.jupiter.api.Test;
import org.springframework.http.HttpStatus;
import org.springframework.test.web.client.MockRestServiceServer;
import org.springframework.web.client.RestClient;

/** 3-10: 데이터 노드 쓰기 실패를 누구 탓으로 볼지 — 검증 상한 초과(413)와 클라이언트 본문 끊김. */
class DataNodePutWireTest {

    private final PlacementClient.Assignment target =
            new PlacementClient.Assignment(2, "replica", 0, 0, "http://dn0", List.of("http://dn1", "http://dn2"), List.of());

    @Test
    void 데이터_노드가_검증_상한을_넘는_blob_을_거절하면_설정_오류로_드러낸다() {
        RestClient.Builder builder = RestClient.builder();
        MockRestServiceServer server = MockRestServiceServer.bindTo(builder).build();
        server.expect(requestTo("http://dn0/blobs?group=2")).andRespond(withStatus(HttpStatus.PAYLOAD_TOO_LARGE));
        DataNodeClient client = new DataNodeClient(builder.build());

        assertThatThrownBy(() -> client.putPrimary(target, InputStream.nullInputStream(), 0))
                .as("다시 시도해도 같으므로 503(NodeUnavailable)이 아니다")
                .isInstanceOf(IllegalStateException.class)
                .hasMessageContaining("OBJSTORE_STRIPE_SIZE");
    }

    @Test
    void 클라이언트_본문을_읽다_실패하면_노드를_탓하지_않는다() {
        RestClient.Builder builder = RestClient.builder();
        MockRestServiceServer server = MockRestServiceServer.bindTo(builder).build();
        server.expect(requestTo("http://dn0/blobs?group=2")).andRespond(withStatus(HttpStatus.CREATED));
        DataNodeClient client = new DataNodeClient(builder.build());
        InputStream aborted = new InputStream() {
            @Override
            public int read() throws IOException {
                throw new IOException("클라이언트가 끊었다");
            }

            @Override
            public int read(byte[] b, int off, int len) throws IOException {
                throw new IOException("클라이언트가 끊었다");
            }
        };

        assertThatThrownBy(() -> client.putPrimary(target, aborted, 10))
                .isInstanceOfSatisfying(NodeUnavailableException.class, e -> {
                    assertThat(e.getMessage()).contains("클라이언트 본문");
                    assertThat(e.failedNodes()).as("쓰기 실패로 알려 그룹을 쉬게 하지 않는다").isEmpty();
                });
    }
}
