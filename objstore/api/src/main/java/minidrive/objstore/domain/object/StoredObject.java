package minidrive.objstore.domain.object;

import java.time.Instant;

/** 저장된 객체(버전) 하나. 메타데이터와, 데이터가 어디 있는지(세그먼트)를 함께 갖는다. */
public record StoredObject(
        ObjectLocator locator,
        VersionId versionId,
        ETag etag,
        ObjectMetadata metadata,
        Instant lastModified,
        Segments segments) implements ObjectVersion {

    public long size() {
        return segments.totalLength();
    }
}
