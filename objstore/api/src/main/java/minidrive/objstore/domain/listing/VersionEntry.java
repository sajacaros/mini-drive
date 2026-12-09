package minidrive.objstore.domain.listing;

import java.time.Instant;
import minidrive.objstore.domain.object.ETag;
import minidrive.objstore.domain.object.ObjectKey;
import minidrive.objstore.domain.object.VersionId;

/** ListObjectVersions 의 한 줄. 삭제 표시면 etag 가 없고 size 는 0 이다. */
public record VersionEntry(ObjectKey key, VersionId versionId, boolean latest, boolean deleteMarker,
                           ETag etag, long size, Instant lastModified) {
}
