package minidrive.objstore.domain.multipart;

import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.function.Function;
import java.util.stream.Collectors;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.object.ETag;
import minidrive.objstore.domain.object.Segments;

/**
 * 멀티파트 완료 규칙. 교재는 "조각을 번호 순서대로 재조립"한다고 했지만, 여기서는 바이트를 옮기지 않고
 * 파트들의 세그먼트를 순서대로 이어 붙인 목록을 만든다.
 */
public final class MultipartAssembly {

    /** 마지막을 뺀 파트의 최소 크기(S3 규칙). */
    public static final long MIN_PART_SIZE = 5L * 1024 * 1024;

    private MultipartAssembly() {
    }

    public record Result(Segments segments, ETag etag) {
    }

    public static Result assemble(List<Part> uploaded, List<CompletedPart> requested) {
        if (requested.isEmpty()) {
            throw new ObjstoreException(ErrorType.INVALID_ARGUMENT, "완료할 파트가 하나도 없다");
        }
        Map<PartNumber, Part> byNumber = uploaded.stream()
                .collect(Collectors.toMap(Part::number, Function.identity()));

        List<Segments> segments = new ArrayList<>();
        List<ETag> etags = new ArrayList<>();
        PartNumber previous = null;
        for (int i = 0; i < requested.size(); i++) {
            CompletedPart wanted = requested.get(i);
            if (previous != null && wanted.number().compareTo(previous) <= 0) {
                throw new ObjstoreException(ErrorType.INVALID_PART_ORDER, "파트 번호는 오름차순이어야 한다");
            }
            Part part = byNumber.get(wanted.number());
            if (part == null || !part.etag().equals(wanted.etag())) {
                throw new ObjstoreException(ErrorType.INVALID_PART,
                        "파트 %d 가 없거나 ETag 가 다르다".formatted(wanted.number().value()));
            }
            boolean last = i == requested.size() - 1;
            if (!last && part.size() < MIN_PART_SIZE) {
                throw new ObjstoreException(ErrorType.PART_TOO_SMALL,
                        "마지막이 아닌 파트 %d 가 5 MiB 보다 작다".formatted(wanted.number().value()));
            }
            segments.add(part.segments());
            etags.add(part.etag());
            previous = wanted.number();
        }
        return new Result(Segments.concat(segments), ETag.ofMultipart(etags));
    }
}
