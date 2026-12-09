package minidrive.objstore.config;

import java.time.Duration;
import minidrive.objstore.adapter.in.scheduler.GarbageCollectionScheduler;
import minidrive.objstore.application.port.in.GarbageCollectionUseCase;
import minidrive.objstore.domain.gc.GcPolicy;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.boot.context.properties.ConfigurationProperties;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.scheduling.TaskScheduler;
import org.springframework.scheduling.concurrent.SimpleAsyncTaskScheduler;

/** 쓰레기 수집 정책과 주기 실행 배선. */
@Configuration
class GarbageCollectionConfiguration {

    /**
     * @param enabled      주기 실행 여부(끄면 /_objstore/gc 로만 돈다)
     * @param interval     실행 간격
     * @param initialDelay 기동 후 첫 실행까지
     * @param grace        안 쓰인 blob 을 지우기까지 기다리는 시간(spec 9.1절)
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

    @Bean
    GcPolicy gcPolicy(GcProperties properties) {
        return new GcPolicy(properties.grace());
    }

    @Bean
    @ConditionalOnProperty(name = "objstore.gc.enabled", havingValue = "true", matchIfMissing = true)
    GarbageCollectionScheduler garbageCollectionScheduler(GarbageCollectionUseCase gc, GcProperties properties) {
        SimpleAsyncTaskScheduler scheduler = new SimpleAsyncTaskScheduler();
        scheduler.setVirtualThreads(true);
        scheduler.setThreadNamePrefix("gc-");
        return new GarbageCollectionScheduler(gc, scheduler, properties.initialDelay(), properties.interval());
    }
}
