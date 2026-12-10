package minidrive.objstore.domain.object;

import java.util.ArrayList;
import java.util.List;

/**
 * 객체 데이터를 이루는 세그먼트 목록(spec/objstore-design.md 4.2절).
 *
 * <p>바이트를 옮기지 않고 목록만 다루므로 멀티파트 완료·복사·범위 읽기가 메타데이터 조작이 된다.
 */
public record Segments(List<Segment> items) {

    public Segments {
        items = List.copyOf(items);
    }

    public static Segments of(Segment... segments) {
        return new Segments(List.of(segments));
    }

    public static Segments concat(List<Segments> parts) {
        List<Segment> all = new ArrayList<>();
        parts.forEach(p -> all.addAll(p.items));
        return new Segments(all);
    }

    public long totalLength() {
        return items.stream().mapToLong(Segment::length).sum();
    }

    /** 객체 기준 [start, end) 바이트에 해당하는 세그먼트들. 경계를 넘는 범위도 나눠 담는다. */
    public Segments slice(long start, long end) {
        if (start < 0 || end < start || end > totalLength()) {
            throw new IllegalArgumentException("범위가 객체 밖이다: [%d, %d)".formatted(start, end));
        }
        List<Segment> out = new ArrayList<>();
        long position = 0;
        for (Segment segment : items) {
            long segStart = position;
            long segEnd = position + segment.length();
            long from = Math.max(start, segStart);
            long to = Math.min(end, segEnd);
            if (from < to) {
                out.add(segment.sub(from - segStart, to - segStart));
            }
            position = segEnd;
        }
        return new Segments(out);
    }

    public Segments slice(ResolvedRange range) {
        return slice(range.start(), range.endExclusive());
    }
}
