package minidrive.objstore.application.port.out;

import java.util.Optional;
import minidrive.objstore.domain.bucket.Bucket;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.bucket.VersioningStatus;

public interface BucketRepository {

    boolean exists(BucketName name);

    Optional<Bucket> find(BucketName name);

    /** 이미 있으면 BUCKET_ALREADY_EXISTS. */
    void create(Bucket bucket);

    /** 버킷이 없으면 BUCKET_NOT_FOUND. */
    void updateVersioning(BucketName name, VersioningStatus status);
}
