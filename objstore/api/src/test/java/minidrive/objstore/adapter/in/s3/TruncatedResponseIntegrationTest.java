package minidrive.objstore.adapter.in.s3;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import java.io.IOException;
import java.io.InputStream;
import java.net.URI;
import java.time.Duration;
import java.time.Instant;
import minidrive.objstore.InMemoryBlobStore;
import minidrive.objstore.TestcontainersConfiguration;
import minidrive.objstore.application.port.out.BlobStore;
import minidrive.objstore.domain.object.Segment;
import org.junit.jupiter.api.Test;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.boot.test.context.TestConfiguration;
import org.springframework.boot.test.web.server.LocalServerPort;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Import;
import org.springframework.context.annotation.Primary;
import software.amazon.awssdk.auth.credentials.AwsBasicCredentials;
import software.amazon.awssdk.auth.credentials.StaticCredentialsProvider;
import software.amazon.awssdk.core.sync.RequestBody;
import software.amazon.awssdk.http.urlconnection.UrlConnectionHttpClient;
import software.amazon.awssdk.regions.Region;
import software.amazon.awssdk.services.s3.S3Client;
import software.amazon.awssdk.services.s3.S3Configuration;

/** 본문을 흘려보내다 저장소가 끊기면 클라이언트가 기다리지 않고 바로 실패를 안다(연결을 끊는다). */
@SpringBootTest(
        webEnvironment = SpringBootTest.WebEnvironment.RANDOM_PORT,
        properties = {
                "objstore.credentials.access-key=test-access",
                "objstore.credentials.secret-key=test-secret",
                "objstore.bootstrap-bucket=truncate",
        })
@Import({TestcontainersConfiguration.class, TruncatedResponseIntegrationTest.FailingStoreConfig.class})
class TruncatedResponseIntegrationTest {

    /** 1 KiB 를 준 뒤 끊기는 데이터 저장소. */
    @TestConfiguration
    static class FailingStoreConfig {
        @Bean
        @Primary
        BlobStore failingBlobStore() {
            return new InMemoryBlobStore() {
                @Override
                public InputStream open(Segment segment) {
                    InputStream real = super.open(segment);
                    return new InputStream() {
                        private int served;

                        @Override
                        public int read() throws IOException {
                            if (served++ >= 1024) {
                                throw new IOException("데이터 노드 연결이 끊겼다");
                            }
                            return real.read();
                        }
                    };
                }
            };
        }
    }

    @LocalServerPort
    int port;

    @Test
    void 응답_도중_저장소가_끊기면_읽기_시간_초과를_기다리지_않는다() {
        S3Client s3 = S3Client.builder()
                .endpointOverride(URI.create("http://localhost:" + port))
                .region(Region.US_EAST_1)
                .credentialsProvider(StaticCredentialsProvider.create(AwsBasicCredentials.create("test-access", "test-secret")))
                .serviceConfiguration(S3Configuration.builder().pathStyleAccessEnabled(true).chunkedEncodingEnabled(false).build())
                .httpClient(UrlConnectionHttpClient.builder().socketTimeout(Duration.ofSeconds(30)).build())
                .overrideConfiguration(c -> c.retryStrategy(r -> r.maxAttempts(1)))
                .build();
        s3.putObject(b -> b.bucket("truncate").key("big"), RequestBody.fromBytes(new byte[100_000]));

        Instant started = Instant.now();
        assertThatThrownBy(() -> s3.getObjectAsBytes(b -> b.bucket("truncate").key("big")))
                .isInstanceOf(Exception.class);
        assertThat(Duration.between(started, Instant.now())).as("읽기 시간 초과(30초)까지 기다리면 안 된다")
                .isLessThan(Duration.ofSeconds(10));
    }
}
