package minidrive.objstore.domain;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import java.util.UUID;
import minidrive.objstore.domain.object.BlobId;
import minidrive.objstore.domain.object.Segment;
import minidrive.objstore.domain.object.Segments;
import org.junit.jupiter.api.Test;

class SegmentsTest {

    private final BlobId a = new BlobId(BlobId.LEGACY_GROUP, UUID.randomUUID());
    private final BlobId b = new BlobId(BlobId.LEGACY_GROUP, UUID.randomUUID());
    // 객체 = a[0,10) + b[100,120) → 총 30 바이트
    private final Segments segments = Segments.of(new Segment(a, 0, 10), new Segment(b, 100, 20));

    @Test
    void 범위가_한_세그먼트_안이면_그_안쪽만_가리킨다() {
        assertThat(segments.slice(2, 5).items()).containsExactly(new Segment(a, 2, 3));
        assertThat(segments.slice(12, 30).items()).containsExactly(new Segment(b, 102, 18));
    }

    @Test
    void 경계를_넘는_범위는_두_세그먼트로_나뉜다() {
        assertThat(segments.slice(8, 13).items())
                .containsExactly(new Segment(a, 8, 2), new Segment(b, 100, 3));
    }

    @Test
    void 전체와_빈_범위() {
        assertThat(segments.slice(0, 30)).isEqualTo(segments);
        assertThat(segments.slice(10, 10).items()).isEmpty();
        assertThat(segments.totalLength()).isEqualTo(30);
    }

    @Test
    void 세그먼트가_수천_개여도_이진_탐색_결과가_순차_탐색과_같다() {
        // 스트라이프 객체(8 MiB × 수천)를 흉내 내되, 길이 0 세그먼트와 들쭉날쭉한 길이를 섞는다
        java.util.Random random = new java.util.Random(42);
        java.util.List<Segment> items = new java.util.ArrayList<>();
        for (int i = 0; i < 6400; i++) {
            long length = i % 97 == 0 ? 0 : 1 + random.nextInt(100);
            items.add(new Segment(new BlobId(BlobId.LEGACY_GROUP, UUID.randomUUID()), random.nextInt(10), length));
        }
        Segments many = new Segments(items);
        long total = items.stream().mapToLong(Segment::length).sum();
        assertThat(many.totalLength()).isEqualTo(total);
        for (int trial = 0; trial < 2000; trial++) {
            long start = (long) (random.nextDouble() * (total + 1));
            long end = start + (long) (random.nextDouble() * (total - start + 1));
            assertThat(many.slice(start, end).items()).as("[%d, %d)", start, end).isEqualTo(naiveSlice(items, start, end));
        }
        assertThat(many.slice(total, total).items()).isEmpty();
        assertThat(many.slice(0, total)).isEqualTo(new Segments(items.stream().filter(s -> s.length() > 0).toList()));
    }

    @Test
    void 스트라이프_경계를_넘는_범위() {
        long stripe = 8L << 20;
        Segments striped = Segments.of(new Segment(a, 0, stripe), new Segment(b, 0, stripe), new Segment(a, 0, 5));
        assertThat(striped.slice(stripe - 1, stripe + 1).items())
                .containsExactly(new Segment(a, stripe - 1, 1), new Segment(b, 0, 1));
        assertThat(striped.slice(stripe, 2 * stripe).items()).containsExactly(new Segment(b, 0, stripe));
        assertThat(striped.slice(2 * stripe + 4, 2 * stripe + 5).items()).containsExactly(new Segment(a, 4, 1));
    }

    @Test
    void 빈_목록() {
        Segments empty = new Segments(java.util.List.of());
        assertThat(empty.totalLength()).isZero();
        assertThat(empty.slice(0, 0).items()).isEmpty();
    }

    /** 옛 구현(앞에서부터 훑기) — 이진 탐색과 대조할 기준. */
    private static java.util.List<Segment> naiveSlice(java.util.List<Segment> items, long start, long end) {
        java.util.List<Segment> out = new java.util.ArrayList<>();
        long position = 0;
        for (Segment segment : items) {
            long segStart = position;
            long segEnd = position + segment.length();
            long from = Math.max(start, segStart);
            long to = Math.min(end, segEnd);
            if (from < to) {
                out.add(new Segment(segment.blobId(), segment.offset() + from - segStart, to - from));
            }
            position = segEnd;
        }
        return out;
    }

    @Test
    void 객체_밖_범위는_거절한다() {
        assertThatThrownBy(() -> segments.slice(0, 31)).isInstanceOf(IllegalArgumentException.class);
    }
}
