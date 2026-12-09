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
    void 객체_밖_범위는_거절한다() {
        assertThatThrownBy(() -> segments.slice(0, 31)).isInstanceOf(IllegalArgumentException.class);
    }
}
