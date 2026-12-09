package minidrive.objstore.domain.listing;

import java.util.Optional;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;

/** ListObjectsV2 요청. delimiter 가 있으면 그 뒤를 공통 접두어로 묶는다. */
public record ListingQuery(
        BucketName bucket,
        String prefix,
        Optional<String> delimiter,
        ListingCursor cursor,
        int maxKeys) {

    public static final int MAX_KEYS_LIMIT = 1000;

    public ListingQuery {
        prefix = prefix == null ? "" : prefix;
        delimiter = delimiter.filter(d -> !d.isEmpty());
        if (maxKeys < 0) {
            throw new ObjstoreException(ErrorType.INVALID_ARGUMENT, "max-keys 는 0 이상이어야 한다");
        }
        maxKeys = Math.min(maxKeys, MAX_KEYS_LIMIT);
    }
}
