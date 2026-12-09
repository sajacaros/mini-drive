package minidrive.objstore.adapter.out.cluster;

import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

/**
 * 클러스터 맵 캐시. 오래되면 다시 받고, 배치 서비스에 닿지 못하면 마지막 맵을 계속 쓴다 — 배치 서비스가 죽어도
 * 읽기는 계속된다(spec 10.1절).
 */
class ClusterMapCache {

    private static final Logger log = LoggerFactory.getLogger(ClusterMapCache.class);

    private final PlacementClient placement;
    private final Duration maxAge;
    private final Clock clock;
    private volatile ClusterMap map = ClusterMap.EMPTY;
    private volatile Instant fetchedAt = Instant.EPOCH;

    ClusterMapCache(PlacementClient placement, Duration maxAge, Clock clock) {
        this.placement = placement;
        this.maxAge = maxAge;
        this.clock = clock;
    }

    ClusterMap current() {
        if (Duration.between(fetchedAt, clock.instant()).compareTo(maxAge) > 0) {
            refresh();
        }
        return map;
    }

    /** 맵이 낡았다고 보이면(그룹을 모름, 노드 실패) 바로 다시 받는다. */
    ClusterMap refresh() {
        try {
            map = placement.fetchMap();
            fetchedAt = clock.instant();
        } catch (NodeUnavailableException e) {
            log.warn("클러스터 맵을 새로 받지 못해 마지막 맵을 쓴다: {}", e.getMessage());
        }
        return map;
    }
}
