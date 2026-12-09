package minidrive.objstore.adapter.out.persistence;

import java.util.List;
import java.util.Optional;
import minidrive.objstore.application.port.out.ObjectRepository;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectSummary;
import minidrive.objstore.domain.object.StoredObject;
import org.springframework.data.domain.Limit;
import org.springframework.stereotype.Component;
import org.springframework.transaction.annotation.Transactional;

@Component
class ObjectPersistenceAdapter implements ObjectRepository {

    private final ObjectJpaRepository objects;
    private final BucketIds bucketIds;

    ObjectPersistenceAdapter(ObjectJpaRepository objects, BucketIds bucketIds) {
        this.objects = objects;
        this.bucketIds = bucketIds;
    }

    @Override
    @Transactional(readOnly = true)
    public Optional<StoredObject> find(ObjectLocator locator) {
        return bucketIds.find(locator.bucket())
                .flatMap(bucketId -> findEntity(bucketId, locator))
                .map(entity -> entity.toDomain(locator.bucket()));
    }

    @Override
    @Transactional
    public void save(StoredObject object) {
        Long bucketId = bucketIds.require(object.locator().bucket());
        objects.lockKey(bucketId.intValue(), object.locator().key().value());
        findEntity(bucketId, object.locator()).ifPresentOrElse(
                existing -> existing.overwriteWith(object),
                () -> objects.save(ObjectEntity.create(bucketId, object)));
    }

    @Override
    @Transactional
    public void delete(ObjectLocator locator) {
        bucketIds.find(locator.bucket())
                .ifPresent(bucketId -> objects.deleteByBucketIdAndKey(bucketId, locator.key().value()));
    }

    @Override
    @Transactional(readOnly = true)
    public List<ObjectSummary> findSummaries(BucketName bucket, String prefix, String afterKey, int limit) {
        return bucketIds.find(bucket)
                .map(bucketId -> objects.findPage(bucketId, likePrefix(prefix), afterKey, Limit.of(limit)))
                .orElse(List.of())
                .stream()
                .map(ObjectEntity::toSummary)
                .toList();
    }

    private Optional<ObjectEntity> findEntity(Long bucketId, ObjectLocator locator) {
        return objects.findByBucketIdAndKeyAndVersionId(bucketId, locator.key().value(), ObjectEntity.NULL_VERSION);
    }

    /** LIKE 의 특수 문자를 이스케이프해 "prefix 로 시작" 패턴을 만든다. */
    static String likePrefix(String prefix) {
        return prefix.replace("\\", "\\\\").replace("%", "\\%").replace("_", "\\_") + "%";
    }
}
