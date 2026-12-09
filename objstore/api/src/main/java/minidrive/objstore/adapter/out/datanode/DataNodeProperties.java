package minidrive.objstore.adapter.out.datanode;

import java.net.URI;
import java.time.Duration;
import org.springframework.boot.context.properties.ConfigurationProperties;

/**
 * @param url            데이터 노드 주소(예: http://objstore-datanode:8080)
 * @param token          데이터 노드와 공유하는 토큰(X-Objstore-Token)
 * @param connectTimeout 연결 제한 시간
 */
@ConfigurationProperties("objstore.datanode")
public record DataNodeProperties(URI url, String token, Duration connectTimeout) {

    public DataNodeProperties {
        connectTimeout = connectTimeout == null ? Duration.ofSeconds(5) : connectTimeout;
    }
}
