package minidrive.objstore.adapter.out.cluster;

import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.util.Collection;
import java.util.List;
import java.util.Map;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.Executor;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

/**
 * 읽기 경로가 닿지 못한 데이터 노드를 배치 서비스에 알린다(spec/objstore-design.md 8.2절). 배치 서비스는 그 노드를
 * 직접 찔러 확인한 뒤 의심으로 표시하고, 여기서는 응답을 받은 뒤 클러스터 맵을 새로 받는다 — 다음 요청부터 그 노드는
 * 읽기 순서의 뒤로, 소거 코드 조각이면 닿지 않는 조각 힌트로 간다(다운 판정 15초를 기다리지 않는다).
 *
 * <p>비동기·최선 노력이다: 읽기 응답을 늦추지 않고, 배치 서비스가 죽어 있어도 읽기는 그대로다. 같은 노드는
 * {@code cooldown}(기본 5초)에 한 번만 보낸다.
 */
class SuspectReporter {

    static final Duration DEFAULT_COOLDOWN = Duration.ofSeconds(5);

    private static final Logger log = LoggerFactory.getLogger(SuspectReporter.class);

    private final PlacementClient placement;
    private final ClusterMapCache map;
    private final Executor executor;
    private final Clock clock;
    private final Duration cooldown;
    private final Map<String, Instant> lastSent = new ConcurrentHashMap<>();

    SuspectReporter(PlacementClient placement, ClusterMapCache map, Executor executor, Clock clock, Duration cooldown) {
        this.placement = placement;
        this.map = map;
        this.executor = executor;
        this.clock = clock;
        this.cooldown = cooldown;
    }

    /** 닿지 못한 노드 주소를 알린다. 바로 돌아온다. */
    void report(Collection<String> nodeUrls) {
        Instant now = clock.instant();
        lastSent.values().removeIf(sent -> Duration.between(sent, now).compareTo(cooldown) >= 0);
        List<String> due = nodeUrls.stream().distinct().filter(url -> {
            boolean[] fresh = {false};
            lastSent.compute(url, (k, sent) -> {
                if (sent == null || Duration.between(sent, now).compareTo(cooldown) >= 0) {
                    fresh[0] = true;
                    return now;
                }
                return sent;
            });
            return fresh[0];
        }).toList();
        if (due.isEmpty()) {
            return;
        }
        try {
            executor.execute(() -> {
                try {
                    placement.suspect(due);
                    map.refresh();
                    log.info("읽기가 닿지 못한 노드를 배치 서비스에 알리고 클러스터 맵을 새로 받았다: {}", due);
                } catch (RuntimeException e) {
                    log.warn("의심 보고 실패(무시한다) {}: {}", due, e.getMessage());
                }
            });
        } catch (RuntimeException e) {
            log.warn("의심 보고를 시작하지 못했다(무시한다) {}: {}", due, e.getMessage());
        }
    }
}
