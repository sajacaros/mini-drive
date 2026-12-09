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
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.object.ObjectKey;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectMetadata;
import minidrive.objstore.domain.object.ResolvedRange;
import minidrive.objstore.domain.object.Segments;
import minidrive.objstore.domain.object.StoredObject;
import org.springframework.stereotype.Service;
import org.springframework.transaction.annotation.Transactional;

/**
 * 객체 쓰기·읽기·삭제·복사.
 *
 * <p>쓰기 순서는 교재대로 데이터 먼저, 메타데이터 나중이다. 사이에서 실패하면 아무도 가리키지 않는 blob 이
 * 남고, 2차의 쓰레기 수집이 치운다. 덮어쓰기·삭제로 더는 안 쓰이는 blob 도 같은 방식으로 회수한다
 * (복사가 blob 을 공유하므로 여기서 바로 지울 수 없다).
 */
@Service
class ObjectService implements ObjectUseCase {

    private final ObjectRepository objects;
    private final BlobStore blobStore;
    private final BlobWriter blobWriter;
    private final BucketGuard bucketGuard;
    private final Clock clock;

    ObjectService(ObjectRepository objects, BlobStore blobStore, BlobWriter blobWriter,
                  BucketGuard bucketGuard, Clock clock) {
        this.objects = objects;
        this.blobStore = blobStore;
        this.blobWriter = blobWriter;
        this.bucketGuard = bucketGuard;
        this.clock = clock;
    }

    @Override
    public StoredObject put(ObjectLocator target, ObjectMetadata metadata, BodyStream body) {
        bucketGuard.requireExists(target.bucket());
        BlobWriter.WrittenBlob blob = blobWriter.write(body);
        StoredObject object = new StoredObject(target, blob.etag(), metadata, clock.instant(), Segments.of(blob.segment()));
        objects.save(object);
        return object;
    }

    @Override
    @Transactional(readOnly = true)
    public StoredObject head(ObjectLocator locator) {
        return objects.find(locator).orElseThrow(() -> notFound(locator));
    }

    @Override
    public InputStream openContent(StoredObject object, ResolvedRange range) {
        return new SegmentedInputStream(object.segments().slice(range), blobStore::open);
    }

    @Override
    public void delete(ObjectLocator locator) {
        bucketGuard.requireExists(locator.bucket());
        objects.delete(locator);
    }

    @Override
    public List<DeleteOutcome> deleteAll(BucketName bucket, List<ObjectKey> keys) {
        bucketGuard.requireExists(bucket);
        List<DeleteOutcome> outcomes = new ArrayList<>(keys.size());
        for (ObjectKey key : keys) {
            outcomes.add(deleteOne(new ObjectLocator(bucket, key)));
        }
        return outcomes;
    }

    private DeleteOutcome deleteOne(ObjectLocator locator) {
        try {
            objects.delete(locator);
            return new DeleteOutcome(locator.key(), Optional.empty());
        } catch (RuntimeException e) {
            return new DeleteOutcome(locator.key(), Optional.of(e.getMessage()));
        }
    }

    @Override
    @Transactional
    public StoredObject copy(ObjectLocator source, ObjectLocator target, Optional<ObjectMetadata> replaceMetadata) {
        StoredObject original = head(source);
        bucketGuard.requireExists(target.bucket());
        StoredObject copied = new StoredObject(
                target,
                original.etag(),
                replaceMetadata.orElse(original.metadata()),
                clock.instant(),
                original.segments());
        objects.save(copied);
        return copied;
    }

    private static ObjstoreException notFound(ObjectLocator locator) {
        return new ObjstoreException(ErrorType.OBJECT_NOT_FOUND, "객체가 없다: " + locator);
    }
}
