package minidrive.objstore.adapter.in.scheduler;

import java.time.Duration;
import java.time.Instant;
import minidrive.objstore.application.port.in.GarbageCollectionUseCase;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.boot.context.event.ApplicationReadyEvent;
import org.springframework.context.event.EventListener;
import org.springframework.scheduling.TaskScheduler;

/** 쓰레기 수집을 주기적으로 돌린다. 여러 인스턴스가 떠 있어도 유스케이스가 하나만 돌게 한다. */
public class GarbageCollectionScheduler {

    private static final Logger log = LoggerFactory.getLogger(GarbageCollectionScheduler.class);

    private final GarbageCollectionUseCase gc;
    private final TaskScheduler scheduler;
    private final Duration initialDelay;
    private final Duration interval;

    public GarbageCollectionScheduler(GarbageCollectionUseCase gc, TaskScheduler scheduler,
                                      Duration initialDelay, Duration interval) {
        this.gc = gc;
        this.scheduler = scheduler;
        this.initialDelay = initialDelay;
        this.interval = interval;
    }

    @EventListener(ApplicationReadyEvent.class)
    public void start() {
        scheduler.scheduleWithFixedDelay(this::runOnce, Instant.now().plus(initialDelay), interval);
        log.info("쓰레기 수집 예약: {} 뒤부터 {} 마다", initialDelay, interval);
    }

    void runOnce() {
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
