package minidrive.objstore.domain.multipart;

import java.time.Instant;
import minidrive.objstore.domain.object.ETag;
import minidrive.objstore.domain.object.Segments;

/** 올라간 파트 하나. UploadPartCopy 로 만든 파트는 세그먼트가 여러 개일 수 있다. */
public record Part(PartNumber number, ETag etag, Segments segments, Instant lastModified) {

    public long size() {
        return segments.totalLength();
    }
}
