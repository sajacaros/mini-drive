package minidrive.objstore.application.service;

import java.time.Clock;
import minidrive.objstore.application.port.in.BucketUseCase;
import minidrive.objstore.application.port.out.BucketRepository;
import minidrive.objstore.domain.bucket.Bucket;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import org.springframework.stereotype.Service;

@Service
class BucketService implements BucketUseCase {

    private final BucketRepository buckets;
    private final Clock clock;

    BucketService(BucketRepository buckets, Clock clock) {
        this.buckets = buckets;
        this.clock = clock;
    }

    @Override
    public void create(BucketName name) {
        buckets.create(new Bucket(name, clock.instant()));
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
}
