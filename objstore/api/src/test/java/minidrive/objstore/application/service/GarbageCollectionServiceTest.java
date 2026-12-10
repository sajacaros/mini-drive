package minidrive.objstore.application.service;

import static org.assertj.core.api.Assertions.assertThat;

import java.io.ByteArrayInputStream;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.Collection;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import java.util.function.Supplier;
import java.util.stream.Collectors;
import minidrive.objstore.InMemoryBlobStore;
import minidrive.objstore.application.port.in.GarbageCollectionUseCase.Report;
import minidrive.objstore.application.port.out.BlobReferences;
import minidrive.objstore.application.port.out.ExclusiveRunner;
import minidrive.objstore.application.port.out.GarbageCandidates;
import minidrive.objstore.domain.gc.GarbageCandidate;
import minidrive.objstore.domain.gc.GcPolicy;
import minidrive.objstore.domain.object.BlobId;
import org.junit.jupiter.api.Test;

/** 포트 뒤를 모두 메모리 구현으로 바꿔 쓰레기 수집 규칙만 본다(스프링·DB 없음). */
class GarbageCollectionServiceTest {

    private static final Duration GRACE = Duration.ofHours(24);

    private final MutableClock clock = new MutableClock(Instant.parse("2026-12-01T00:00:00Z"));
    private final InMemoryBlobStore blobs = new InMemoryBlobStore().withClock(clock);
    private final Set<BlobId> referenced = new HashSet<>();
    private final FakeCandidates candidates = new FakeCandidates();
    private boolean lockHeldElsewhere;
    private final ExclusiveRunner exclusive = new ExclusiveRunner() {
        @Override
        public <T> Optional<T> runExclusively(String name, Supplier<T> task) {
            return lockHeldElsewhere ? Optional.empty() : Optional.ofNullable(task.get());
        }
    };
    private final BlobReferences references = ids -> ids.stream().filter(referenced::contains).collect(Collectors.toSet());
    private final GarbageCollectionService gc =
            new GarbageCollectionService(blobs, references, candidates, exclusive, new GcPolicy(GRACE), clock);

    private BlobId newBlob() {
        return blobs.put(new ByteArrayInputStream(new byte[] {1, 2, 3}), 3).id();
    }

    @Test
    void 안_쓰이는_blob_은_유예_시간이_지난_뒤에야_지운다() {
        BlobId orphan = newBlob();
        clock.advance(GRACE.plusMinutes(1)); // 막 만든 blob 은 건너뛰므로 그만큼 지난 뒤

        Report first = gc.collect();
        assertThat(first.newCandidates()).isEqualTo(1);
        assertThat(first.deleted()).isZero();
        assertThat(blobs.contains(orphan)).isTrue();

        clock.advance(GRACE.minusMinutes(1));
        assertThat(gc.collect().deleted()).as("유예 시간 전").isZero();

        clock.advance(Duration.ofMinutes(2));
        assertThat(gc.collect().deleted()).isEqualTo(1);
        assertThat(blobs.contains(orphan)).isFalse();
        assertThat(candidates.byId).isEmpty();
    }

    @Test
    void 쓰이는_blob_과_막_만든_blob_은_건드리지_않는다() {
        BlobId live = newBlob();
        referenced.add(live);
        clock.advance(GRACE.plusHours(1));
        BlobId fresh = newBlob(); // 메타데이터 커밋 전일 수 있다

        Report report = gc.collect();
        assertThat(report.scanned()).isEqualTo(1);
        assertThat(report.newCandidates()).isZero();
        clock.advance(GRACE.multipliedBy(3));
        referenced.add(fresh);
        gc.collect();
        gc.collect();
        assertThat(blobs.contains(live)).isTrue();
        assertThat(blobs.contains(fresh)).isTrue();
    }

    @Test
    void 후보였다가_다시_쓰이게_된_blob_은_후보에서_빠진다() {
        BlobId blob = newBlob();
        clock.advance(GRACE.plusMinutes(1));
        gc.collect(); // 후보가 된다(예: 원본 객체가 지워졌다)

        referenced.add(blob); // 복사가 커밋되어 다시 가리킨다
        clock.advance(GRACE.plusMinutes(1));
        Report report = gc.collect();
        assertThat(report.revived()).isEqualTo(1);
        assertThat(report.deleted()).isZero();
        assertThat(blobs.contains(blob)).isTrue();
    }

    @Test
    void 표시와_정리_사이에_참조가_생기면_지우지_않는다() {
        BlobId blob = newBlob();
        clock.advance(GRACE.plusMinutes(1));
        gc.collect(); // 후보가 된다
        clock.advance(GRACE.plusMinutes(1));

        // 같은 실행 안에서: 표시 단계는 안 쓰인다고 보고, 정리 단계의 재확인에서는 쓰인다고 답한다
        int[] calls = {0};
        BlobReferences raceyReferences = ids -> ++calls[0] == 1 ? Set.of() : Set.copyOf(ids);
        GarbageCollectionService racey =
                new GarbageCollectionService(blobs, raceyReferences, candidates, exclusive, new GcPolicy(GRACE), clock);

        assertThat(racey.collect().deleted()).isZero();
        assertThat(blobs.contains(blob)).isTrue();
        assertThat(calls[0]).as("표시 1번 + 정리 재확인 1번").isEqualTo(2);
    }

    @Test
    void 다른_인스턴스가_돌고_있으면_건너뛴다() {
        lockHeldElsewhere = true;
        assertThat(gc.collect().skipped()).isTrue();
    }

    private static final class FakeCandidates implements GarbageCandidates {
        final Map<BlobId, Instant> byId = new HashMap<>();

        @Override
        public int addIfAbsent(Collection<BlobId> ids, Instant seenAt) {
            int added = 0;
            for (BlobId id : ids) {
                if (byId.putIfAbsent(id, seenAt) == null) {
                    added++;
                }
            }
            return added;
        }

        @Override
        public int remove(Collection<BlobId> ids) {
            int removed = 0;
            for (BlobId id : ids) {
                if (byId.remove(id) != null) {
                    removed++;
                }
            }
            return removed;
        }

        @Override
        public List<GarbageCandidate> findSeenBefore(Instant seenBefore, int limit) {
            return byId.entrySet().stream()
                    .filter(e -> e.getValue().isBefore(seenBefore))
                    .limit(limit)
                    .map(e -> new GarbageCandidate(e.getKey(), e.getValue()))
                    .toList();
        }
    }

    private static final class MutableClock extends Clock {
        private Instant now;

        MutableClock(Instant start) {
            this.now = start;
        }

        void advance(Duration duration) {
            now = now.plus(duration);
        }

        @Override
        public Instant instant() {
            return now;
        }

        @Override
        public ZoneOffset getZone() {
            return ZoneOffset.UTC;
        }

        @Override
        public Clock withZone(java.time.ZoneId zone) {
            return this;
        }
    }
}
