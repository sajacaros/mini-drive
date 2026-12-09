package minidrive.objstore.adapter.in.scheduler;

import java.time.Duration;
import java.time.Instant;
import minidrive.objstore.application.port.in.GarbageCollectionUseCase;
import minidrive.objstore.application.port.in.UploadExpiryUseCase;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.boot.context.event.ApplicationReadyEvent;
import org.springframework.context.event.EventListener;
import org.springframework.scheduling.TaskScheduler;

/**
 * 주기 정비: 만료된 멀티파트 업로드 중단 → 쓰레기 수집. 이 순서라야 중단된 업로드의 파트가 같은 회차에
 * 후보로 잡힌다. 여러 인스턴스가 떠 있어도 각 유스케이스가 하나만 돌게 한다.
 */
public class MaintenanceScheduler {

    private static final Logger log = LoggerFactory.getLogger(MaintenanceScheduler.class);

    private final UploadExpiryUseCase uploadExpiry;
    private final GarbageCollectionUseCase gc;
    private final TaskScheduler scheduler;
    private final Duration initialDelay;
    private final Duration interval;

    public MaintenanceScheduler(UploadExpiryUseCase uploadExpiry, GarbageCollectionUseCase gc, TaskScheduler scheduler,
                                Duration initialDelay, Duration interval) {
        this.uploadExpiry = uploadExpiry;
        this.gc = gc;
        this.scheduler = scheduler;
        this.initialDelay = initialDelay;
        this.interval = interval;
    }

    @EventListener(ApplicationReadyEvent.class)
    public void start() {
        scheduler.scheduleWithFixedDelay(this::runOnce, Instant.now().plus(initialDelay), interval);
        log.info("정비 예약(업로드 만료 → 쓰레기 수집): {} 뒤부터 {} 마다", initialDelay, interval);
    }

    void runOnce() {
        try {
            int aborted = uploadExpiry.abortExpiredUploads();
            if (aborted > 0) {
                log.info("만료된 멀티파트 업로드 {}건 중단", aborted);
            }
        } catch (RuntimeException e) {
            log.error("멀티파트 업로드 만료 실패", e);
        }
        try {
            GarbageCollectionUseCase.Report report = gc.collect();
            if (!report.skipped() && (report.newCandidates() > 0 || report.deleted() > 0)) {
                log.info("쓰레기 수집: {}", report);
            }
        } catch (RuntimeException e) {
            log.error("쓰레기 수집 실패", e);
        }
    }
}
