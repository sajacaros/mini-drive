package minidrive.objstore.domain.bucket;

import java.time.Instant;

/** 객체를 담는 논리적 그릇. */
public record Bucket(BucketName name, Instant createdAt, VersioningStatus versioning) {

    public static Bucket create(BucketName name, Instant createdAt) {
        return new Bucket(name, createdAt, VersioningStatus.UNVERSIONED);
    }
}
