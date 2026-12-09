package minidrive.objstore.adapter.out.cluster;

import java.net.URI;
import java.time.Duration;
import org.springframework.boot.context.properties.ConfigurationProperties;

/**
 * @param placementUrl   배치 서비스 주소(예: http://objstore-placement:8081)
 * @param token          클러스터 공유 토큰(배치 서비스·데이터 노드)
 * @param mapRefresh     클러스터 맵을 다시 받아 오는 간격
 * @param connectTimeout 연결 제한 시간
 */
@ConfigurationProperties("objstore.cluster")
public record ClusterProperties(URI placementUrl, String token, Duration mapRefresh, Duration connectTimeout) {

    public ClusterProperties {
        mapRefresh = mapRefresh == null ? Duration.ofSeconds(5) : mapRefresh;
        connectTimeout = connectTimeout == null ? Duration.ofSeconds(5) : connectTimeout;
    }
}
