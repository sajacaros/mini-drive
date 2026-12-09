package minidrive.objstore.domain.listing;

import java.util.List;
import java.util.Optional;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.object.VersionId;

/** ListObjectVersions 요청과 결과. 키 오름차순, 같은 키 안에서는 최신순. */
public final class VersionListing {

    private VersionListing() {
    }

    /** 이어 읽기 위치. versionId 가 비면 그 키의 모든 버전 다음부터다. */
    public record Position(String key, Optional<VersionId> versionId) {
    }

    public record Query(BucketName bucket, String prefix, Optional<Position> after, int maxKeys) {

        public Query {
            prefix = prefix == null ? "" : prefix;
            if (maxKeys < 0) {
                throw new ObjstoreException(ErrorType.INVALID_ARGUMENT, "max-keys 는 0 이상이어야 한다");
            }
            maxKeys = Math.min(maxKeys, ListingQuery.MAX_KEYS_LIMIT);
        }
    }

    /** next 가 있으면 잘린 것이다. */
    public record Page(List<VersionEntry> entries, Optional<Position> next) {

        public Page {
            entries = List.copyOf(entries);
        }
    }
}
