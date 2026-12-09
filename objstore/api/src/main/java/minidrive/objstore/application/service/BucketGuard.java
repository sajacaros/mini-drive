package minidrive.objstore.application.service;

import minidrive.objstore.application.port.out.BucketRepository;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import org.springframework.stereotype.Component;

/** 없는 버킷에 데이터를 쓰기 전에 거절한다 — 쓸모없는 blob 을 만들지 않으려고. */
@Component
class BucketGuard {

    private final BucketRepository buckets;

    BucketGuard(BucketRepository buckets) {
        this.buckets = buckets;
    }

    void requireExists(BucketName name) {
        if (!buckets.exists(name)) {
            throw new ObjstoreException(ErrorType.BUCKET_NOT_FOUND, "버킷이 없다: " + name);
        }
    }
}
