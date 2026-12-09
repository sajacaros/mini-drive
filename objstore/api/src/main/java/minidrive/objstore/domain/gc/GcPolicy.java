package minidrive.objstore.domain.gc;

import java.time.Duration;
import java.util.Objects;

/** 쓰레기 수집 정책. grace 는 안 쓰인 blob 을 지우기 전 기다리는 시간이자, 막 만든 blob 을 건너뛰는 기준이다. */
public record GcPolicy(Duration grace) {

    public GcPolicy {
        Objects.requireNonNull(grace);
        if (grace.isNegative()) {
            throw new IllegalArgumentException("유예 시간은 0 이상이어야 한다");
        }
    }
}
