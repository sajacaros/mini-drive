package minidrive.objstore.application.service;

import java.time.Clock;
import java.time.Instant;
import java.util.HashSet;
import java.util.List;
import java.util.Optional;
import java.util.Set;
import minidrive.objstore.application.port.in.GarbageCollectionUseCase;
import minidrive.objstore.application.port.out.BlobReferences;
import minidrive.objstore.application.port.out.BlobStore;
import minidrive.objstore.application.port.out.ExclusiveRunner;
import minidrive.objstore.application.port.out.GarbageCandidates;
import minidrive.objstore.domain.gc.GarbageCandidate;
import minidrive.objstore.domain.gc.GcPolicy;
import minidrive.objstore.domain.object.BlobId;
import org.springframework.stereotype.Service;

/**
 * 표시·정리 쓰레기 수집(교재 9장, spec/objstore-design.md 9.1절).
 *
 * <ol>
 *   <li>표시: 데이터 노드의 blob 을 메타데이터 세그먼트와 대조해, 안 쓰이는 것을 후보로 적는다(처음 본 시각).
 *       다시 쓰이게 된 후보는 뺀다.</li>
 *   <li>정리: 유예 시간이 지나도록 후보인 blob 을 한 번 더 확인하고 데이터 노드에서 지운다.
 *       공간은 데이터 노드의 압축이 회수한다.</li>
 * </ol>
 */
@Service
class GarbageCollectionService implements GarbageCollectionUseCase {

    static final String LOCK_NAME = "objstore-gc";
    private static final int PAGE = 1000;

    private final BlobStore blobStore;
    private final BlobReferences references;
    private final GarbageCandidates candidates;
    private final ExclusiveRunner exclusive;
    private final GcPolicy policy;
    private final Clock clock;

    GarbageCollectionService(BlobStore blobStore, BlobReferences references, GarbageCandidates candidates,
                             ExclusiveRunner exclusive, GcPolicy policy, Clock clock) {
        this.blobStore = blobStore;
        this.references = references;
        this.candidates = candidates;
        this.exclusive = exclusive;
        this.policy = policy;
        this.clock = clock;
    }

    @Override
    public Report collect() {
        return exclusive.runExclusively(LOCK_NAME, this::collectNow).orElseGet(Report::skippedRun);
    }

    private Report collectNow() {
        Instant now = clock.instant();
        Instant threshold = now.minus(policy.grace());
        Mark mark = markUnreferenced(now, threshold);
        int deleted = sweepExpired(threshold);
        return new Report(false, mark.scanned, mark.newCandidates, mark.revived, deleted);
    }

    private record Mark(int scanned, int newCandidates, int revived) {
    }

    /** 유예 시간보다 먼저 만들어진 blob 만 본다 — 막 업로드돼 메타데이터 커밋을 기다리는 blob 은 건너뛴다. */
    private Mark markUnreferenced(Instant now, Instant createdBefore) {
        int scanned = 0;
        int added = 0;
        int revived = 0;
        Optional<BlobId> after = Optional.empty();
        while (true) {
            List<BlobStore.StoredBlob> page = blobStore.list(after, createdBefore, PAGE);
            if (page.isEmpty()) {
                break;
            }
            List<BlobId> ids = page.stream().map(BlobStore.StoredBlob::id).toList();
            Set<BlobId> referenced = references.findReferenced(ids);
            Set<BlobId> unreferenced = new HashSet<>(ids);
            unreferenced.removeAll(referenced);

            added += candidates.addIfAbsent(unreferenced, now);
            revived += candidates.remove(referenced);
            scanned += ids.size();
            after = Optional.of(ids.getLast());
        }
        return new Mark(scanned, added, revived);
    }

    private int sweepExpired(Instant seenBefore) {
        int deleted = 0;
        while (true) {
            List<GarbageCandidate> expired = candidates.findSeenBefore(seenBefore, PAGE);
            if (expired.isEmpty()) {
                return deleted;
            }
            List<BlobId> ids = expired.stream().map(GarbageCandidate::blobId).toList();
            Set<BlobId> stillReferenced = references.findReferenced(ids);
            for (BlobId id : ids) {
                if (!stillReferenced.contains(id)) {
                    blobStore.delete(id);
                    deleted++;
                }
            }
            candidates.remove(ids);
        }
    }
}
