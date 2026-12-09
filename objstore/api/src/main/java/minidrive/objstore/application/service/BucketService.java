package minidrive.objstore.application.service;

import java.time.Clock;
import minidrive.objstore.application.port.in.BucketUseCase;
import minidrive.objstore.application.port.out.BucketRepository;
import minidrive.objstore.domain.bucket.Bucket;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.bucket.VersioningStatus;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import org.springframework.stereotype.Service;

@Service
class BucketService implements BucketUseCase {

    private final BucketRepository buckets;
    private final BucketGuard bucketGuard;
    private final Clock clock;

    BucketService(BucketRepository buckets, BucketGuard bucketGuard, Clock clock) {
        this.buckets = buckets;
        this.bucketGuard = bucketGuard;
        this.clock = clock;
    }

    @Override
    public void create(BucketName name) {
        buckets.create(Bucket.create(name, clock.instant()));
    }

    @Override
    public void createIfMissing(BucketName name) {
        if (buckets.exists(name)) {
            return;
        }
        try {
            create(name);
        } catch (ObjstoreException e) {
            if (e.type() != ErrorType.BUCKET_ALREADY_EXISTS) {
                throw e;
            }
        }
    }

    @Override
    public boolean exists(BucketName name) {
        return buckets.exists(name);
    }

    @Override
    public VersioningStatus versioning(BucketName name) {
        return bucketGuard.require(name).versioning();
    }

    @Override
    public void changeVersioning(BucketName name, VersioningStatus status) {
        VersioningStatus next = bucketGuard.require(name).versioning().changeTo(status);
        buckets.updateVersioning(name, next);
    }
}
