package minidrive.objstore.adapter.out.persistence;

import java.time.Instant;
import java.util.List;
import java.util.Optional;
import minidrive.objstore.application.port.out.MultipartRepository;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.multipart.MultipartUpload;
import minidrive.objstore.domain.multipart.Part;
import minidrive.objstore.domain.multipart.UploadId;
import minidrive.objstore.domain.object.ObjectLocator;
import org.springframework.data.domain.Limit;
import org.springframework.stereotype.Component;
import org.springframework.transaction.annotation.Transactional;

@Component
class MultipartPersistenceAdapter implements MultipartRepository {

    private final MultipartUploadJpaRepository uploads;
    private final PartJpaRepository parts;
    private final BucketIds bucketIds;

    MultipartPersistenceAdapter(MultipartUploadJpaRepository uploads, PartJpaRepository parts, BucketIds bucketIds) {
        this.uploads = uploads;
        this.parts = parts;
        this.bucketIds = bucketIds;
    }

    @Override
    @Transactional
    public void create(MultipartUpload upload) {
        Long bucketId = bucketIds.require(upload.target().bucket());
        uploads.save(MultipartUploadEntity.create(bucketId, upload));
    }

    @Override
    @Transactional(readOnly = true)
    public Optional<MultipartUpload> find(UploadId id, ObjectLocator target) {
        return matching(uploads.findByUploadId(id.value()), target).map(entity -> entity.toDomain(target));
    }

    @Override
    @Transactional
    public Optional<MultipartUpload> findForUpdate(UploadId id, ObjectLocator target) {
        return matching(uploads.findLockedByUploadId(id.value()), target).map(entity -> entity.toDomain(target));
    }

    @Override
    @Transactional
    public void savePart(UploadId id, ObjectLocator target, Part part) {
        MultipartUploadEntity upload = matching(uploads.findLockedByUploadId(id.value()), target)
                .orElseThrow(() -> new ObjstoreException(ErrorType.UPLOAD_NOT_FOUND, "멀티파트 업로드가 없다: " + id));
        parts.findByUploadPkAndPartNumber(upload.id(), part.number().value()).ifPresentOrElse(
                existing -> existing.overwriteWith(part),
                () -> parts.save(PartEntity.create(upload.id(), part)));
    }

    @Override
    @Transactional(readOnly = true)
    public List<Part> findParts(UploadId id, int afterPartNumber, int limit) {
        return uploads.findByUploadId(id.value())
                .map(upload -> parts.findByUploadPkAndPartNumberGreaterThanOrderByPartNumberAsc(
                        upload.id(), afterPartNumber, Limit.of(limit)))
                .orElse(List.of())
                .stream()
                .map(PartEntity::toDomain)
                .toList();
    }

    @Override
    @Transactional
    public void delete(UploadId id) {
        uploads.deleteByUploadId(id.value());
    }

    @Override
    @Transactional(readOnly = true)
    public List<UploadId> findInitiatedBefore(Instant initiatedBefore, int limit) {
        return uploads.findUploadIdsInitiatedBefore(initiatedBefore, Limit.of(limit)).stream()
                .map(UploadId::new)
                .toList();
    }

    /** uploadId 가 맞아도 다른 버킷·키로 시작한 업로드면 없는 것으로 본다. */
    private Optional<MultipartUploadEntity> matching(Optional<MultipartUploadEntity> upload, ObjectLocator target) {
        Optional<Long> bucketId = bucketIds.find(target.bucket());
        return upload.filter(u -> bucketId.isPresent() && u.isFor(bucketId.get(), target.key().value()));
    }
}
