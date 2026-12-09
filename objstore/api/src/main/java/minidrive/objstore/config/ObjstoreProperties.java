package minidrive.objstore.config;

import java.time.Duration;
import org.springframework.boot.context.properties.ConfigurationProperties;

/**
 * @param bootstrapBucket 기동할 때 없으면 만들 버킷(비우면 만들지 않는다). Mini Drive 의 S3_BUCKET.
 * @param maxClockSkew    헤더 서명 시각과 서버 시각의 허용 차이(S3 는 15분)
 */
@ConfigurationProperties("objstore")
public record ObjstoreProperties(String bootstrapBucket, Duration maxClockSkew) {

    public ObjstoreProperties {
        maxClockSkew = maxClockSkew == null ? Duration.ofMinutes(15) : maxClockSkew;
    }
}
