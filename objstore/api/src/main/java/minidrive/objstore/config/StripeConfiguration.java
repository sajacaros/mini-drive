package minidrive.objstore.config;

import minidrive.objstore.domain.object.StripePolicy;
import org.springframework.boot.context.properties.ConfigurationProperties;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.util.unit.DataSize;

/** API 스트라이프 크기 배선(spec 4.4절). 범위를 벗어나면 기동이 실패한다 — 데이터 노드 검증 상한을 넘는 blob 을 막으려고. */
@Configuration
class StripeConfiguration {

    /** @param size 본문을 이 크기마다 잘라 blob 으로 쓴다(OBJSTORE_STRIPE_SIZE, 기본 8MB = 8 MiB) */
    @ConfigurationProperties("objstore.stripe")
    record StripeProperties(DataSize size) {

        StripeProperties {
            size = size == null ? DataSize.ofBytes(StripePolicy.DEFAULT_SIZE) : size;
        }
    }

    @Bean
    StripePolicy stripePolicy(StripeProperties properties) {
        return new StripePolicy(properties.size().toBytes());
    }
}
