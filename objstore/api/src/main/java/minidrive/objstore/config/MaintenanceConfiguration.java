package minidrive.objstore.config;

import java.time.Duration;
import minidrive.objstore.adapter.in.scheduler.MaintenanceScheduler;
import minidrive.objstore.application.port.in.GarbageCollectionUseCase;
import minidrive.objstore.application.port.in.UploadExpiryUseCase;
import minidrive.objstore.domain.gc.GcPolicy;
import minidrive.objstore.domain.multipart.UploadExpiryPolicy;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.boot.context.properties.ConfigurationProperties;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.scheduling.concurrent.SimpleAsyncTaskScheduler;

/** 정비 작업(멀티파트 만료·쓰레기 수집)의 정책과 주기 실행 배선. */
@Configuration
class MaintenanceConfiguration {

    /**
     * @param enabled      주기 실행 여부(끄면 /_objstore/* 로만 돈다)
     * @param interval     실행 간격
     * @param initialDelay 기동 후 첫 실행까지
     * @param grace        안 쓰인 blob 을 지우기까지 기다리는 시간(spec 5.1절)
     */
    @ConfigurationProperties("objstore.gc")
    record GcProperties(Boolean enabled, Duration interval, Duration initialDelay, Duration grace) {

        GcProperties {
            enabled = enabled == null || enabled;
            interval = interval == null ? Duration.ofHours(1) : interval;
            initialDelay = initialDelay == null ? Duration.ofMinutes(5) : initialDelay;
            grace = grace == null ? Duration.ofHours(24) : grace;
        }
    }

    /** @param expireAfter 시작한 지 이만큼 지나도 끝나지 않은 업로드는 중단한다 */
    @ConfigurationProperties("objstore.multipart")
    record MultipartProperties(Duration expireAfter) {

        MultipartProperties {
            expireAfter = expireAfter == null ? Duration.ofDays(7) : expireAfter;
        }
    }

    @Bean
    GcPolicy gcPolicy(GcProperties properties) {
        return new GcPolicy(properties.grace());
    }

    @Bean
    UploadExpiryPolicy uploadExpiryPolicy(MultipartProperties properties) {
        return new UploadExpiryPolicy(properties.expireAfter());
    }

    @Bean
    @ConditionalOnProperty(name = "objstore.gc.enabled", havingValue = "true", matchIfMissing = true)
    MaintenanceScheduler maintenanceScheduler(UploadExpiryUseCase uploadExpiry, GarbageCollectionUseCase gc,
                                              GcProperties properties) {
        SimpleAsyncTaskScheduler scheduler = new SimpleAsyncTaskScheduler();
        scheduler.setVirtualThreads(true);
        scheduler.setThreadNamePrefix("maintenance-");
        return new MaintenanceScheduler(uploadExpiry, gc, scheduler, properties.initialDelay(), properties.interval());
    }
}
