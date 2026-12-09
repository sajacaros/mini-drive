package minidrive.objstore.adapter.in.s3.controller;

import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import java.io.IOException;
import java.util.Optional;
import minidrive.objstore.adapter.in.s3.request.CopySource;
import minidrive.objstore.adapter.in.s3.request.MetadataHeaders;
import minidrive.objstore.adapter.in.s3.request.RequestBodies;
import minidrive.objstore.adapter.in.s3.xml.S3XmlResponses;
import minidrive.objstore.application.port.in.ObjectUseCase;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectMetadata;
import minidrive.objstore.domain.object.StoredObject;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.DeleteMapping;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PutMapping;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestMethod;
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
        StoredObject stored = objects.put(target, MetadataHeaders.from(request), RequestBodies.stream(request));
        return ResponseEntity.ok().eTag(stored.etag().quoted()).build();
    }

    @PutMapping(params = "!uploadId", headers = CopySource.HEADER)
    ResponseEntity<byte[]> copy(ObjectLocator target, HttpServletRequest request) {
        Optional<ObjectMetadata> replace = CopySource.replacesMetadata(request)
                ? Optional.of(MetadataHeaders.from(request))
                : Optional.empty();
        StoredObject copied = objects.copy(CopySource.locator(request), target, replace);
        return BucketController.xml(S3XmlResponses.copyObjectResult(copied));
    }

    @GetMapping(params = "!uploadId")
    void get(ObjectLocator target, HttpServletRequest request, HttpServletResponse response) throws IOException {
        new ObjectDownload(objects, objects.head(target), request, response).send(true);
    }

    @RequestMapping(method = RequestMethod.HEAD)
    void head(ObjectLocator target, HttpServletRequest request, HttpServletResponse response) throws IOException {
        new ObjectDownload(objects, objects.head(target), request, response).send(false);
    }

    @DeleteMapping(params = "!uploadId")
    ResponseEntity<Void> delete(ObjectLocator target) {
        objects.delete(target);
        return ResponseEntity.noContent().build();
    }
}
