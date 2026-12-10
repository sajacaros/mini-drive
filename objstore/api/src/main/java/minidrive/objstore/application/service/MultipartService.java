package minidrive.objstore.application.service;

import java.time.Clock;
import java.util.List;
import java.util.Optional;
import minidrive.objstore.application.port.in.BodyStream;
import minidrive.objstore.application.port.in.MultipartUseCase;
import minidrive.objstore.application.port.out.MultipartRepository;
import minidrive.objstore.application.port.out.ObjectRepository;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.multipart.CompletedPart;
import minidrive.objstore.domain.multipart.MultipartAssembly;
import minidrive.objstore.domain.multipart.MultipartUpload;
import minidrive.objstore.domain.multipart.Part;
import minidrive.objstore.domain.multipart.PartNumber;
import minidrive.objstore.domain.multipart.UploadId;
import minidrive.objstore.domain.object.ByteRange;
import minidrive.objstore.domain.object.ETag;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectMetadata;
import minidrive.objstore.domain.object.ResolvedRange;
import minidrive.objstore.domain.object.StoredObject;
import minidrive.objstore.domain.object.VersionId;
import minidrive.objstore.domain.object.VersioningRules;
import org.springframework.stereotype.Service;
import org.springframework.transaction.annotation.Transactional;

/**
 * 멀티파트 업로드(교재 그림 25). 완료는 파트 세그먼트를 이어 붙인 목록을 적는 일이라 바이트를 옮기지 않는다.
 * 완료되거나 중단된 업로드의 파트 blob(쓰이지 않은 것)은 2차 쓰레기 수집이 회수한다.
 */
@Service
class MultipartService implements MultipartUseCase {

    private final MultipartRepository uploads;
    private final ObjectRepository objects;
    private final ObjectVersions versions;
    private final BlobWriter blobWriter;
    private final BucketGuard bucketGuard;
    private final Clock clock;

    MultipartService(MultipartRepository uploads, ObjectRepository objects, ObjectVersions versions,
                     BlobWriter blobWriter, BucketGuard bucketGuard, Clock clock) {
        this.uploads = uploads;
        this.objects = objects;
        this.versions = versions;
        this.blobWriter = blobWriter;
        this.bucketGuard = bucketGuard;
        this.clock = clock;
    }

    @Override
    public MultipartUpload initiate(ObjectLocator target, ObjectMetadata metadata) {
        bucketGuard.require(target.bucket());
        MultipartUpload upload = new MultipartUpload(UploadId.generate(), target, metadata, clock.instant());
        uploads.create(upload);
        return upload;
    }

    @Override
    public Part uploadPart(ObjectLocator target, UploadId uploadId, PartNumber number, BodyStream body) {
        requireUpload(uploadId, target);
        // 파트도 스트라이프로 잘린다(spec 4.4절). 같은 번호로 다시 올리면 옛 파트의 blob 들은 더는 아무도 가리키지 않아
        // 쓰레기 수집이 회수한다 — 객체 덮어쓰기와 같은 방식. 바로 지우지 않는 것은 같은 파트로 완료 중인 요청이 옛 세그먼트를 이미 객체에 적었을 수 있어서다(수집은 지우기 전에 참조를 다시 본다)
        BlobWriter.Written written = blobWriter.write(body);
        Part part = new Part(number, written.etag(), written.segments(), clock.instant());
        uploads.savePart(uploadId, target, part);
        return part;
    }

    @Override
    @Transactional
    public Part uploadPartCopy(ObjectLocator target, UploadId uploadId, PartNumber number,
                               ObjectLocator source, Optional<VersionId> sourceVersion,
                               Optional<ByteRange> sourceRange) {
        requireUpload(uploadId, target);
        StoredObject original = versions.requireData(source, sourceVersion);
        ResolvedRange range = sourceRange.map(r -> r.resolve(original.size()))
                .orElse(ResolvedRange.whole(original.size()));
        ETag etag = ETag.derived("%s|%d-%d".formatted(original.etag().value(), range.start(), range.endExclusive()));
        Part part = new Part(number, etag, original.segments().slice(range), clock.instant());
        uploads.savePart(uploadId, target, part);
        return part;
    }

    @Override
    @Transactional(readOnly = true)
    public PartsPage listParts(ObjectLocator target, UploadId uploadId, int afterPartNumber, int maxParts) {
        requireUpload(uploadId, target);
        List<Part> fetched = uploads.findParts(uploadId, afterPartNumber, maxParts + 1);
        if (fetched.size() <= maxParts) {
            return new PartsPage(fetched, Optional.empty());
        }
        List<Part> page = fetched.subList(0, maxParts);
        return new PartsPage(page, Optional.of(page.getLast().number().value()));
    }

    @Override
    @Transactional
    public StoredObject complete(ObjectLocator target, UploadId uploadId, List<CompletedPart> requested) {
        MultipartUpload upload = uploads.findForUpdate(uploadId, target).orElseThrow(() -> noSuchUpload(uploadId));
        List<Part> uploaded = uploads.findParts(uploadId, 0, PartNumber.MAX);
        MultipartAssembly.Result assembled = MultipartAssembly.assemble(uploaded, requested);
        VersionId version = VersioningRules.versionForWrite(bucketGuard.require(target.bucket()).versioning());
        StoredObject object = new StoredObject(target, version, assembled.etag(), upload.metadata(), clock.instant(),
                assembled.segments());
        objects.save(object);
        uploads.delete(uploadId);
        return object;
    }

    @Override
    @Transactional
    public void abort(ObjectLocator target, UploadId uploadId) {
        uploads.findForUpdate(uploadId, target).orElseThrow(() -> noSuchUpload(uploadId));
        uploads.delete(uploadId);
    }

    private void requireUpload(UploadId uploadId, ObjectLocator target) {
        uploads.find(uploadId, target).orElseThrow(() -> noSuchUpload(uploadId));
    }

    private static ObjstoreException noSuchUpload(UploadId uploadId) {
        return new ObjstoreException(ErrorType.UPLOAD_NOT_FOUND, "멀티파트 업로드가 없다: " + uploadId);
    }
}
