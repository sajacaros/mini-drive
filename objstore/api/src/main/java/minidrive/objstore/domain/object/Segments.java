package minidrive.objstore.domain.object;

import java.util.ArrayList;
import java.util.List;

/**
 * 객체 데이터를 이루는 세그먼트 목록(spec/objstore-design.md 4.2절).
 *
 * <p>바이트를 옮기지 않고 목록만 다루므로 멀티파트 완료·복사·범위 읽기가 메타데이터 조작이 된다.
 * API 가 본문을 스트라이프(기본 8 MiB)로 잘라 쓰므로 큰 객체는 세그먼트가 수천 개다(수십 GB → 수천).
 * 그래서 누적 끝 위치를 미리 계산해 두고 범위의 시작 세그먼트를 이진 탐색으로 찾는다.
 */
public final class Segments {

    private final List<Segment> items;
    /** ends[i] = 세그먼트 0..i 길이의 합 = 세그먼트 i 의 객체 기준 끝 위치(배타). */
    private final long[] ends;

    public Segments(List<Segment> items) {
        this.items = List.copyOf(items);
        this.ends = new long[this.items.size()];
        long position = 0;
        for (int i = 0; i < ends.length; i++) {
            position += this.items.get(i).length();
            ends[i] = position;
        }
    }

    public static Segments of(Segment... segments) {
        return new Segments(List.of(segments));
    }

    public static Segments concat(List<Segments> parts) {
        List<Segment> all = new ArrayList<>();
        parts.forEach(p -> all.addAll(p.items));
        return new Segments(all);
    }

    public List<Segment> items() {
        return items;
    }

    public long totalLength() {
        return ends.length == 0 ? 0 : ends[ends.length - 1];
    }

    /** 객체 기준 [start, end) 바이트에 해당하는 세그먼트들. 경계를 넘는 범위도 나눠 담는다. */
    public Segments slice(long start, long end) {
        if (start < 0 || end < start || end > totalLength()) {
            throw new IllegalArgumentException("범위가 객체 밖이다: [%d, %d)".formatted(start, end));
        }
        List<Segment> out = new ArrayList<>();
        for (int i = firstEndingAfter(start); i < items.size(); i++) {
            long segEnd = ends[i];
            long segStart = segEnd - items.get(i).length();
            if (segStart >= end) {
                break;
            }
            long from = Math.max(start, segStart);
            long to = Math.min(end, segEnd);
            if (from < to) {
                out.add(items.get(i).sub(from - segStart, to - segStart));
            }
        }
        return new Segments(out);
    }

    public Segments slice(ResolvedRange range) {
        return slice(range.start(), range.endExclusive());
    }

    /** ends[i] > position 인 가장 작은 i(없으면 크기) — position 바이트를 담은 세그먼트. 길이 0 세그먼트는 건너뛴다. */
    int firstEndingAfter(long position) {
        int low = 0;
        int high = ends.length;
        while (low < high) {
            int mid = (low + high) >>> 1;
            if (ends[mid] > position) {
                high = mid;
            } else {
                low = mid + 1;
            }
        }
        return low;
    }

    @Override
    public boolean equals(Object other) {
        return other instanceof Segments that && items.equals(that.items);
    }

    @Override
    public int hashCode() {
        return items.hashCode();
    }

    @Override
    public String toString() {
        return "Segments" + items;
    }
}
