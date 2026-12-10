package minidrive.objstore.adapter.out.cluster;

import java.net.http.HttpClient;
import java.time.Clock;
import java.util.concurrent.Executors;
import minidrive.objstore.application.port.out.BlobStore;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.http.client.JdkClientHttpRequestFactory;
import org.springframework.web.client.RestClient;

/** 데이터 라우팅 어댑터 배선. 배치 서비스·데이터 노드는 같은 클러스터 토큰으로 인증한다. */
@Configuration
class ClusterConfiguration {

    private static final String TOKEN_HEADER = "X-Objstore-Token";

    @Bean
    BlobStore clusterBlobStore(ClusterProperties properties, Clock clock) {
        HttpClient http = HttpClient.newBuilder()
                .version(HttpClient.Version.HTTP_1_1)
                .connectTimeout(properties.connectTimeout())
                .build();
        RestClient.Builder base = RestClient.builder()
                .requestFactory(new JdkClientHttpRequestFactory(http))
                .defaultHeader(TOKEN_HEADER, properties.token());
        PlacementClient placement = new PlacementClient(base.clone().baseUrl(properties.placementUrl().toString()).build());
        ClusterMapCache map = new ClusterMapCache(placement, properties.mapRefresh(), clock);
        // 의심 보고는 읽기 응답을 붙잡지 않게 가상 스레드에서 보낸다(배치 서비스가 확인 탐침으로 최대 1초 붙잡는다)
        SuspectReporter suspects = new SuspectReporter(placement, map,
                Executors.newThreadPerTaskExecutor(Thread.ofVirtual().name("objstore-suspect-", 0).factory()), clock,
                SuspectReporter.DEFAULT_COOLDOWN);
        return new ClusterBlobStore(placement, map, new DataNodeClient(base.build()), suspects);
    }
}
