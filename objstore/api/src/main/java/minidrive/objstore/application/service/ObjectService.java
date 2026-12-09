package minidrive.objstore.application.service;

import java.io.InputStream;
import java.time.Clock;
import java.util.ArrayList;
import java.util.List;
import java.util.Optional;
import minidrive.objstore.application.port.in.BodyStream;
import minidrive.objstore.application.port.in.ObjectUseCase;
import minidrive.objstore.application.port.out.BlobStore;
import minidrive.objstore.application.port.out.ObjectRepository;
import minidrive.objstore.domain.bucket.Bucket;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.object.DeleteMarker;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectMetadata;
import minidrive.objstore.domain.object.ResolvedRange;
import minidrive.objstore.domain.object.Segments;
import minidrive.objstore.domain.object.StoredObject;
import minidrive.objstore.domain.object.VersionId;
import minidrive.objstore.domain.object.VersioningRules;
import org.springframework.stereotype.Service;
import org.springframework.transaction.annotation.Transactional;

/**
 * 객체 쓰기·읽기·삭제·복사. 버킷 버전 상태에 따라 무엇을 만들지는 {@link VersioningRules} 가 정한다.
 *
 * <p>쓰기 순서는 교재대로 데이터 먼저, 메타데이터 나중이다. 사이에서 실패하면 아무도 가리키지 않는 blob 이
 * 남고 쓰레기 수집이 치운다. 덮어쓰기·삭제로 더는 안 쓰이는 blob 도 같은 방식으로 회수한다.
 */
@Service
class ObjectService implements ObjectUseCase {

    private final ObjectRepository objects;
    private final ObjectVersions versions;
    private final BlobStore blobStore;
    private final BlobWriter blobWriter;
    private final BucketGuard bucketGuard;
    private final Clock clock;

    ObjectService(ObjectRepository objects, ObjectVersions versions, BlobStore blobStore, BlobWriter blobWriter,
                  BucketGuard bucketGuard, Clock clock) {
        this.objects = objects;
        this.versions = versions;
        this.blobStore = blobStore;
        this.blobWriter = blobWriter;
        this.bucketGuard = bucketGuard;
        this.clock = clock;
    }

    @Override
    public StoredObject put(ObjectLocator target, ObjectMetadata metadata, BodyStream body) {
        Bucket bucket = bucketGuard.require(target.bucket());
        BlobWriter.WrittenBlob blob = blobWriter.write(body);
        StoredObject object = new StoredObject(target, VersioningRules.versionForWrite(bucket.versioning()),
                blob.etag(), metadata, clock.instant(), Segments.of(blob.segment()));
        objects.save(object);
        return object;
    }

    @Override
    @Transactional(readOnly = true)
    public StoredObject head(ObjectLocator locator, Optional<VersionId> versionId) {
        return versions.requireData(locator, versionId);
    }

    @Override
    public InputStream openContent(StoredObject object, ResolvedRange range) {
        return new SegmentedInputStream(object.segments().slice(range), blobStore::open);
    }

    @Override
    public DeleteResult delete(ObjectLocator locator, Optional<VersionId> versionId) {
        Bucket bucket = bucketGuard.require(locator.bucket());
        if (versionId.isPresent()) {
            return objects.deleteVersion(locator, versionId.get())
                    .map(removed -> new DeleteResult(visible(removed.versionId()), removed instanceof DeleteMarker))
                    .orElse(new DeleteResult(versionId, false));
        }
        Optional<DeleteMarker> marker = VersioningRules.markerForDelete(bucket.versioning(), locator, clock.instant());
        if (marker.isEmpty()) {
            objects.deleteVersion(locator, VersionId.NULL);
            return new DeleteResult(Optional.empty(), false);
        }
        objects.save(marker.get());
        return new DeleteResult(visible(marker.get().versionId()), true);
    }

    @Override
    public List<DeleteOutcome> deleteAll(BucketName bucket, List<DeleteTarget> targets) {
        bucketGuard.require(bucket);
        List<DeleteOutcome> outcomes = new ArrayList<>(targets.size());
        for (DeleteTarget target : targets) {
            ObjectLocator locator = new ObjectLocator(bucket, target.key());
            try {
                outcomes.add(new DeleteOutcome(target, Optional.of(delete(locator, target.versionId())), Optional.empty()));
            } catch (RuntimeException e) {
                outcomes.add(new DeleteOutcome(target, Optional.empty(), Optional.of(e.getMessage())));
            }
        }
        return outcomes;
    }

    @Override
    @Transactional
    public StoredObject copy(ObjectLocator source, Optional<VersionId> sourceVersion, ObjectLocator target,
                             Optional<ObjectMetadata> replaceMetadata) {
        StoredObject original = versions.requireData(source, sourceVersion);
        Bucket bucket = bucketGuard.require(target.bucket());
        StoredObject copied = new StoredObject(
                target,
                VersioningRules.versionForWrite(bucket.versioning()),
                original.etag(),
                replaceMetadata.orElse(original.metadata()),
                clock.instant(),
                original.segments());
        objects.save(copied);
        return copied;
    }

    /** null 버전은 응답에 버전 id 로 내보이지 않는다. */
    private static Optional<VersionId> visible(VersionId id) {
        return id.isNull() ? Optional.empty() : Optional.of(id);
    }
}
