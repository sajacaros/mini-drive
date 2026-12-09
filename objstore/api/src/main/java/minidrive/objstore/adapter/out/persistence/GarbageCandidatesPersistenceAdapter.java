package minidrive.objstore.adapter.out.persistence;

import java.time.Instant;
import java.util.Collection;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import java.util.UUID;
import minidrive.objstore.application.port.out.GarbageCandidates;
import minidrive.objstore.domain.gc.GarbageCandidate;
import minidrive.objstore.domain.object.BlobId;
import org.springframework.data.domain.Limit;
import org.springframework.stereotype.Component;
import org.springframework.transaction.annotation.Transactional;

@Component
class GarbageCandidatesPersistenceAdapter implements GarbageCandidates {

    private final GarbageCandidateJpaRepository candidates;

    GarbageCandidatesPersistenceAdapter(GarbageCandidateJpaRepository candidates) {
        this.candidates = candidates;
    }

    @Override
    @Transactional
    public int addIfAbsent(Collection<BlobId> ids, Instant seenAt) {
        if (ids.isEmpty()) {
            return 0;
        }
        Set<UUID> existing = new HashSet<>(candidates.findExistingIds(uuids(ids)));
        List<GarbageCandidateEntity> fresh = ids.stream()
                .filter(id -> !existing.contains(id.value()))
                .distinct()
                .map(id -> new GarbageCandidateEntity(id, seenAt))
                .toList();
        candidates.saveAll(fresh);
        return fresh.size();
    }

    @Override
    @Transactional
    public int remove(Collection<BlobId> ids) {
        return ids.isEmpty() ? 0 : candidates.deleteByIds(uuids(ids));
    }

    @Override
    @Transactional(readOnly = true)
    public List<GarbageCandidate> findSeenBefore(Instant seenBefore, int limit) {
        return candidates.findByFirstSeenAtBeforeOrderByFirstSeenAtAsc(seenBefore, Limit.of(limit)).stream()
                .map(GarbageCandidateEntity::toDomain)
                .toList();
    }

    private static List<UUID> uuids(Collection<BlobId> ids) {
        return ids.stream().map(BlobId::value).toList();
    }
}
