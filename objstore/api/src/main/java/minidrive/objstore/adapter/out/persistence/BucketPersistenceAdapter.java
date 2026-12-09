package minidrive.objstore.adapter.out.persistence;

import java.util.Optional;
import minidrive.objstore.application.port.out.BucketRepository;
import minidrive.objstore.domain.bucket.Bucket;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.bucket.VersioningStatus;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import org.springframework.dao.DataIntegrityViolationException;
import org.springframework.stereotype.Component;
import org.springframework.transaction.annotation.Transactional;

@Component
class BucketPersistenceAdapter implements BucketRepository {

    private final BucketJpaRepository buckets;

    BucketPersistenceAdapter(BucketJpaRepository buckets) {
        this.buckets = buckets;
    }

    @Override
    @Transactional(readOnly = true)
    public boolean exists(BucketName name) {
        return buckets.existsByName(name.value());
    }

    @Override
    @Transactional(readOnly = true)
    public Optional<Bucket> find(BucketName name) {
        return buckets.findByName(name.value()).map(BucketEntity::toDomain);
    }

    @Override
    @Transactional
    public void updateVersioning(BucketName name, VersioningStatus status) {
        buckets.findByName(name.value())
                .orElseThrow(() -> new ObjstoreException(ErrorType.BUCKET_NOT_FOUND, "버킷이 없다: " + name))
                .changeVersioning(status);
    }

    @Override
    @Transactional
    public void create(Bucket bucket) {
        if (buckets.existsByName(bucket.name().value())) {
            throw alreadyExists(bucket.name());
        }
        try {
            buckets.saveAndFlush(BucketEntity.from(bucket));
        } catch (DataIntegrityViolationException e) {
            throw alreadyExists(bucket.name());
        }
    }

    private static ObjstoreException alreadyExists(BucketName name) {
        return new ObjstoreException(ErrorType.BUCKET_ALREADY_EXISTS, "버킷이 이미 있다: " + name);
    }
}
