package minidrive.objstore.adapter.in.s3.controller;

import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import java.io.IOException;
import java.util.Optional;
import minidrive.objstore.adapter.in.s3.request.ChecksumHeaders;
import minidrive.objstore.adapter.in.s3.request.CopySource;
import minidrive.objstore.adapter.in.s3.request.MetadataHeaders;
import minidrive.objstore.adapter.in.s3.request.RequestBodies;
import minidrive.objstore.adapter.in.s3.request.VersionHeaders;
import minidrive.objstore.adapter.in.s3.xml.S3XmlResponses;
import minidrive.objstore.application.port.in.BodyStream;
import minidrive.objstore.application.port.in.ObjectUseCase;
import minidrive.objstore.application.port.in.ObjectUseCase.DeleteResult;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectMetadata;
import minidrive.objstore.domain.object.StoredObject;
import org.springframework.http.HttpHeaders;
import org.springframework.http.MediaType;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.DeleteMapping;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PutMapping;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestMethod;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

/** 객체 수준 동작: PutObject, CopyObject, GetObject, HeadObject, DeleteObject. */
@RestController
@RequestMapping("/{bucket}/**")
class ObjectController {

    private final ObjectUseCase objects;

    ObjectController(ObjectUseCase objects) {
        this.objects = objects;
    }

    @PutMapping(params = "!uploadId", headers = "!" + CopySource.HEADER)
    ResponseEntity<Void> put(ObjectLocator target, HttpServletRequest request) {
        BodyStream body = RequestBodies.stream(request);
        StoredObject stored = objects.put(target, MetadataHeaders.from(request), body);
        HttpHeaders headers = new HttpHeaders();
        VersionHeaders.put(headers, VersionHeaders.VERSION_ID, stored.versionId());
        ChecksumHeaders.echo(body.expectedChecksum(), headers);
        return ResponseEntity.ok().headers(headers).eTag(stored.etag().quoted()).build();
    }

    @PutMapping(params = "!uploadId", headers = CopySource.HEADER)
    ResponseEntity<byte[]> copy(ObjectLocator target, HttpServletRequest request) {
        Optional<ObjectMetadata> replace = CopySource.replacesMetadata(request)
                ? Optional.of(MetadataHeaders.from(request))
                : Optional.empty();
        CopySource.Source source = CopySource.source(request);
        StoredObject copied = objects.copy(source.locator(), source.versionId(), target, replace);
        HttpHeaders headers = new HttpHeaders();
        VersionHeaders.put(headers, VersionHeaders.VERSION_ID, copied.versionId());
        source.versionId().ifPresent(v -> VersionHeaders.put(headers, VersionHeaders.COPY_SOURCE_VERSION_ID, v));
        return ResponseEntity.ok().headers(headers).contentType(MediaType.APPLICATION_XML)
                .body(S3XmlResponses.copyObjectResult(copied));
    }

    @GetMapping(params = "!uploadId")
    void get(ObjectLocator target, @RequestParam(required = false) String versionId,
             HttpServletRequest request, HttpServletResponse response) throws IOException {
        StoredObject object = objects.head(target, VersionHeaders.parse(versionId));
        new ObjectDownload(objects, object, request, response).send(true);
    }

    @RequestMapping(method = RequestMethod.HEAD)
    void head(ObjectLocator target, @RequestParam(required = false) String versionId,
              HttpServletRequest request, HttpServletResponse response) throws IOException {
        StoredObject object = objects.head(target, VersionHeaders.parse(versionId));
        new ObjectDownload(objects, object, request, response).send(false);
    }

    @DeleteMapping(params = "!uploadId")
    ResponseEntity<Void> delete(ObjectLocator target, @RequestParam(required = false) String versionId) {
        DeleteResult result = objects.delete(target, VersionHeaders.parse(versionId));
        HttpHeaders headers = new HttpHeaders();
        result.versionId().ifPresent(v -> headers.set(VersionHeaders.VERSION_ID, v.value()));
        if (result.deleteMarker()) {
            headers.set(VersionHeaders.DELETE_MARKER, "true");
        }
        return ResponseEntity.noContent().headers(headers).build();
    }
}
