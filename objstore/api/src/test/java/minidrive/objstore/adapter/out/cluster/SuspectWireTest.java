package minidrive.objstore.adapter.out.cluster;

import static org.springframework.test.web.client.match.MockRestRequestMatchers.content;
import static org.springframework.test.web.client.match.MockRestRequestMatchers.method;
import static org.springframework.test.web.client.match.MockRestRequestMatchers.requestTo;
import static org.springframework.test.web.client.response.MockRestResponseCreators.withSuccess;

import java.util.List;
import org.junit.jupiter.api.Test;
import org.springframework.http.HttpMethod;
import org.springframework.http.MediaType;
import org.springframework.test.web.client.MockRestServiceServer;
import org.springframework.web.client.RestClient;

/** 3-7: 배치 서비스에 보내는 /suspect 본문. 읽기 실패는 노드만, 쓰기 실패는 그룹도 싣는다. */
class SuspectWireTest {

    @Test
    void 읽기_보고는_그룹_없이_쓰기_보고는_그룹을_싣는다() {
        RestClient.Builder builder = RestClient.builder().baseUrl("http://placement");
        MockRestServiceServer server = MockRestServiceServer.bindTo(builder).build();
        server.expect(requestTo("http://placement/suspect")).andExpect(method(HttpMethod.POST))
                .andExpect(content().json("""
                        {"urls":["http://dn1"],"reporter":"api"}""", org.springframework.test.json.JsonCompareMode.STRICT))
                .andRespond(withSuccess("{\"suspected\":1}", MediaType.APPLICATION_JSON));
        server.expect(requestTo("http://placement/suspect")).andExpect(method(HttpMethod.POST))
                .andExpect(content().json("""
                        {"urls":["http://dn8"],"reporter":"api","group":5}""", org.springframework.test.json.JsonCompareMode.STRICT))
                .andRespond(withSuccess("{\"suspected\":0,\"cooled\":true}", MediaType.APPLICATION_JSON));
        PlacementClient placement = new PlacementClient(builder.build());
        placement.suspect(List.of("http://dn1"));
        placement.reportWriteFailure(5, List.of("http://dn8"));
        server.verify();
    }
}
