package minidrive.objstore.domain.object;

import java.util.Optional;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;

/**
 * 요청한 바이트 범위(객체 크기를 모를 때의 표현). {@link #resolve(long)} 로 실제 범위가 된다.
 *
 * <p>단일 범위 "bytes=a-b", "bytes=a-", "bytes=-n" 만 다룬다. 해석할 수 없는 형식(여러 범위 등)은
 * 무시하고 전체를 준다 — RFC 9110 이 허용하는 동작이고 S3 도 여러 범위를 지원하지 않는다.
 */
public sealed interface ByteRange {

    ResolvedRange resolve(long size);

    static Optional<ByteRange> parse(String header) {
        if (header == null) {
            return Optional.empty();
        }
        String spec = header.strip();
        if (!spec.startsWith("bytes=") || spec.contains(",")) {
            return Optional.empty();
        }
        spec = spec.substring("bytes=".length()).strip();
        int dash = spec.indexOf('-');
        if (dash < 0) {
            return Optional.empty();
        }
        try {
            String first = spec.substring(0, dash).strip();
            String last = spec.substring(dash + 1).strip();
            if (first.isEmpty()) {
                return Optional.of(new Suffix(Long.parseLong(last)));
            }
            long from = Long.parseLong(first);
            if (last.isEmpty()) {
                return Optional.of(new FromTo(from, Long.MAX_VALUE));
            }
            long to = Long.parseLong(last);
            return to < from ? Optional.empty() : Optional.of(new FromTo(from, to));
        } catch (NumberFormatException e) {
            return Optional.empty();
        }
    }

    /** bytes=first-last (last 포함). last 가 없으면 Long.MAX_VALUE. */
    record FromTo(long first, long last) implements ByteRange {
        @Override
        public ResolvedRange resolve(long size) {
            if (first < 0 || first >= size) {
                throw unsatisfiable(size);
            }
            return new ResolvedRange(first, Math.min(last, size - 1) + 1, size);
        }
    }

    /** bytes=-length (끝에서 length 바이트). */
    record Suffix(long length) implements ByteRange {
        @Override
        public ResolvedRange resolve(long size) {
            if (length <= 0 || size == 0) {
                throw unsatisfiable(size);
            }
            return new ResolvedRange(Math.max(size - length, 0), size, size);
        }
    }

    private static ObjstoreException unsatisfiable(long size) {
        return new ObjstoreException(ErrorType.RANGE_NOT_SATISFIABLE, "객체 크기 " + size + " 로는 만족할 수 없는 범위다");
    }
}
