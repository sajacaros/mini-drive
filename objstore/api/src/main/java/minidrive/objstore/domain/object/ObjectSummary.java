package minidrive.objstore.domain.object;

import java.time.Instant;

/** 목록 조회에 나오는 객체 요약. 세그먼트는 싣지 않는다. */
public record ObjectSummary(ObjectKey key, long size, ETag etag, Instant lastModified) {
}
