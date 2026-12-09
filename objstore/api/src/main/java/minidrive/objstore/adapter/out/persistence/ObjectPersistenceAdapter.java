package minidrive.objstore.adapter.out.persistence;

import java.util.List;
import java.util.Optional;
import minidrive.objstore.application.port.out.ObjectRepository;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.listing.VersionEntry;
import minidrive.objstore.domain.listing.VersionListing;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectSummary;
import minidrive.objstore.domain.object.ObjectVersion;
import minidrive.objstore.domain.object.VersionId;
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
    public Optional<ObjectVersion> findLatest(ObjectLocator locator) {
        return bucketIds.find(locator.bucket())
                .flatMap(bucketId -> objects.findByBucketIdAndKeyAndLatestTrue(bucketId, locator.key().value()))
                .map(entity -> entity.toDomain(locator.bucket()));
    }

    @Override
    @Transactional(readOnly = true)
    public Optional<ObjectVersion> findVersion(ObjectLocator locator, VersionId versionId) {
        return bucketIds.find(locator.bucket())
                .flatMap(bucketId -> findEntity(bucketId, locator, versionId))
                .map(entity -> entity.toDomain(locator.bucket()));
    }

    /**
     * null 버전은 지우고 새로 넣는다 — 제자리에서 고치면 행 id 순서(= 버전 순서)가 틀어진다.
     * 지운 행을 먼저 flush 해야 (버킷, 키, 버전) 유니크 제약에 걸리지 않는다(Hibernate 는 삽입을 삭제보다 먼저 보낸다).
     */
    @Override
    @Transactional
    public void save(ObjectVersion version) {
        Long bucketId = bucketIds.require(version.locator().bucket());
        String key = version.locator().key().value();
        objects.lockKey(bucketId.intValue(), key);
        if (version.versionId().isNull()) {
            findEntity(bucketId, version.locator(), VersionId.NULL).ifPresent(previous -> {
                objects.delete(previous);
                objects.flush();
            });
        }
        objects.demoteLatest(bucketId, key);
        objects.save(ObjectEntity.latest(bucketId, version));
    }

    @Override
    @Transactional
    public Optional<ObjectVersion> deleteVersion(ObjectLocator locator, VersionId versionId) {
        Optional<Long> bucketId = bucketIds.find(locator.bucket());
        if (bucketId.isEmpty()) {
            return Optional.empty();
        }
        String key = locator.key().value();
        objects.lockKey(bucketId.get().intValue(), key);
        Optional<ObjectEntity> found = findEntity(bucketId.get(), locator, versionId);
        if (found.isEmpty()) {
            return Optional.empty();
        }
        ObjectEntity entity = found.get();
        ObjectVersion removed = entity.toDomain(locator.bucket());
        boolean wasLatest = entity.isLatest();
        objects.delete(entity);
        objects.flush();
        if (wasLatest) {
            objects.findFirstByBucketIdAndKeyOrderByIdDesc(bucketId.get(), key).ifPresent(ObjectEntity::promoteToLatest);
        }
        return Optional.of(removed);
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

    @Override
    @Transactional(readOnly = true)
    public List<VersionEntry> findVersions(BucketName bucket, String prefix, Optional<VersionListing.Position> after,
                                           int limit) {
        Optional<Long> bucketId = bucketIds.find(bucket);
        if (bucketId.isEmpty()) {
            return List.of();
        }
        String pattern = likePrefix(prefix);
        List<ObjectEntity> rows = after
                .flatMap(position -> position.versionId().map(versionId ->
                        objects.findVersionsAfterVersion(bucketId.get(), pattern, position.key(),
                                rowIdOf(bucketId.get(), bucket, position.key(), versionId), Limit.of(limit))))
                .orElseGet(() -> objects.findVersionsAfterKey(bucketId.get(), pattern,
                        after.map(VersionListing.Position::key).orElse(""), Limit.of(limit)));
        return rows.stream().map(ObjectEntity::toVersionEntry).toList();
    }

    private Long rowIdOf(Long bucketId, BucketName bucket, String key, VersionId versionId) {
        return objects.findByBucketIdAndKeyAndVersionId(bucketId, key, versionId.value())
                .map(ObjectEntity::id)
                .orElseThrow(() -> new ObjstoreException(ErrorType.INVALID_ARGUMENT,
                        "version-id-marker 가 가리키는 버전이 없다: " + bucket + "/" + key + "?versionId=" + versionId));
    }

    private Optional<ObjectEntity> findEntity(Long bucketId, ObjectLocator locator, VersionId versionId) {
        return objects.findByBucketIdAndKeyAndVersionId(bucketId, locator.key().value(), versionId.value());
    }

    /** LIKE 의 특수 문자를 이스케이프해 "prefix 로 시작" 패턴을 만든다. */
    static String likePrefix(String prefix) {
        return prefix.replace("\\", "\\\\").replace("%", "\\%").replace("_", "\\_") + "%";
    }
}
