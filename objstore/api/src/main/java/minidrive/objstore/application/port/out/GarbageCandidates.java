package minidrive.objstore.application.port.out;

import java.time.Instant;
import java.util.Collection;
import java.util.List;
import minidrive.objstore.domain.gc.GarbageCandidate;
import minidrive.objstore.domain.object.BlobId;

/** 쓰레기 후보 목록. 처음 관측한 시각을 지켜야 하므로 이미 있는 후보는 덮어쓰지 않는다. */
public interface GarbageCandidates {

    /** 없는 것만 seenAt 으로 넣고, 새로 넣은 수를 돌려준다. */
    int addIfAbsent(Collection<BlobId> ids, Instant seenAt);

    /** 지운 수를 돌려준다. */
    int remove(Collection<BlobId> ids);

    /** 처음 관측이 seenBefore 이전인 후보를 limit 개까지. */
    List<GarbageCandidate> findSeenBefore(Instant seenBefore, int limit);
}
