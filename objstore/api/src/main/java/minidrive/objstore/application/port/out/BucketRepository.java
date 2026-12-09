package minidrive.objstore.application.port.out;

import minidrive.objstore.domain.bucket.Bucket;
import minidrive.objstore.domain.bucket.BucketName;

public interface BucketRepository {

    boolean exists(BucketName name);

    /** 이미 있으면 BUCKET_ALREADY_EXISTS. */
    void create(Bucket bucket);
}
