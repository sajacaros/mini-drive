package minidrive.objstore.adapter.in.s3.auth;

import org.springframework.boot.context.properties.ConfigurationProperties;

/** 이 서버가 아는 유일한 키 쌍(관리자). IAM·버킷 정책은 두지 않는다. */
@ConfigurationProperties("objstore.credentials")
public record S3Credentials(String accessKey, String secretKey) {

    public S3Credentials {
        if (accessKey == null || accessKey.isBlank() || secretKey == null || secretKey.isBlank()) {
            throw new IllegalArgumentException("objstore.credentials.access-key·secret-key 가 필요하다");
        }
    }
}
