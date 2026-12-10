package minidrive.objstore.adapter.in.s3.controller;

import jakarta.servlet.http.HttpServletRequest;
import minidrive.objstore.adapter.in.s3.request.ChecksumHeaders;
import minidrive.objstore.adapter.in.s3.request.CopySource;
import minidrive.objstore.adapter.in.s3.request.MetadataHeaders;
import minidrive.objstore.adapter.in.s3.request.RequestBodies;
import minidrive.objstore.adapter.in.s3.request.VersionHeaders;
import minidrive.objstore.adapter.in.s3.xml.S3XmlRequests;
import minidrive.objstore.adapter.in.s3.xml.S3XmlResponses;
import minidrive.objstore.application.port.in.BodyStream;
import minidrive.objstore.application.port.in.MultipartUseCase;
import minidrive.objstore.application.port.in.MultipartUseCase.PartsPage;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.multipart.Part;
import minidrive.objstore.domain.multipart.PartNumber;
import minidrive.objstore.domain.multipart.UploadId;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.StoredObject;
import org.springframework.http.HttpHeaders;
import org.springframework.http.MediaType;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.DeleteMapping;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.PutMapping;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

/** 멀티파트 업로드: 시작 → 파트 업로드(복사) → 목록 → 완료/중단. */
@RestController
@RequestMapping("/{bucket}/**")
class MultipartController {

    /** CompleteMultipartUpload 본문 상한: 파트 10,000개를 담을 수 있는 크기. */
    private static final int MAX_COMPLETE_BODY = 2 * 1024 * 1024;
    private static final int MAX_PARTS_PER_PAGE = 1000;

    private final MultipartUseCase multipart;

    MultipartController(MultipartUseCase multipart) {
        this.multipart = multipart;
    }

    @PostMapping(params = "uploads")
    ResponseEntity<byte[]> initiate(ObjectLocator target, HttpServletRequest request) {
        return BucketController.xml(S3XmlResponses.initiateMultipartUpload(
                multipart.initiate(target, MetadataHeaders.from(request))));
    }

    @PutMapping(params = {"partNumber", "uploadId"}, headers = "!" + CopySource.HEADER)
    ResponseEntity<Void> uploadPart(ObjectLocator target,
                                    @RequestParam int partNumber,
                                    @RequestParam String uploadId,
                                    HttpServletRequest request) {
        BodyStream body = RequestBodies.stream(request);
        Part part = multipart.uploadPart(target, new UploadId(uploadId), new PartNumber(partNumber), body);
        HttpHeaders headers = new HttpHeaders();
        ChecksumHeaders.echo(body.expectedChecksum(), headers);
        return ResponseEntity.ok().headers(headers).eTag(part.etag().quoted()).build();
    }

    @PutMapping(params = {"partNumber", "uploadId"}, headers = CopySource.HEADER)
    ResponseEntity<byte[]> uploadPartCopy(ObjectLocator target,
                                          @RequestParam int partNumber,
                                          @RequestParam String uploadId,
                                          HttpServletRequest request) {
        CopySource.Source source = CopySource.source(request);
        Part part = multipart.uploadPartCopy(target, new UploadId(uploadId), new PartNumber(partNumber),
                source.locator(), source.versionId(), CopySource.range(request));
        return BucketController.xml(S3XmlResponses.copyPartResult(part));
    }

    @GetMapping(params = "uploadId")
    ResponseEntity<byte[]> listParts(ObjectLocator target,
                                     @RequestParam String uploadId,
                                     @RequestParam(name = "max-parts", defaultValue = "1000") int maxParts,
                                     @RequestParam(name = "part-number-marker", defaultValue = "0") int marker) {
        if (maxParts < 1 || marker < 0) {
            throw new ObjstoreException(ErrorType.INVALID_ARGUMENT, "max-parts 는 1 이상, part-number-marker 는 0 이상");
        }
        int limit = Math.min(maxParts, MAX_PARTS_PER_PAGE);
        UploadId id = new UploadId(uploadId);
        PartsPage page = multipart.listParts(target, id, marker, limit);
        return BucketController.xml(S3XmlResponses.listParts(target, id, marker, limit, page));
    }

    @PostMapping(params = "uploadId")
    ResponseEntity<byte[]> complete(ObjectLocator target, @RequestParam String uploadId, HttpServletRequest request) {
        var parts = S3XmlRequests.completedParts(RequestBodies.readSmall(request, MAX_COMPLETE_BODY));
        StoredObject object = multipart.complete(target, new UploadId(uploadId), parts);
        HttpHeaders headers = new HttpHeaders();
        VersionHeaders.put(headers, VersionHeaders.VERSION_ID, object.versionId());
        return ResponseEntity.ok().headers(headers).contentType(MediaType.APPLICATION_XML)
                .body(S3XmlResponses.completeMultipartUpload(object));
    }

    @DeleteMapping(params = "uploadId")
    ResponseEntity<Void> abort(ObjectLocator target, @RequestParam String uploadId) {
        multipart.abort(target, new UploadId(uploadId));
        return ResponseEntity.noContent().build();
    }
}
