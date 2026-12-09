package minidrive.objstore.adapter.in.s3.controller;

import jakarta.servlet.http.HttpServletRequest;
import java.util.Optional;
import minidrive.objstore.adapter.in.s3.error.S3ErrorCode;
import minidrive.objstore.adapter.in.s3.error.S3Exception;
import minidrive.objstore.adapter.in.s3.request.BucketSubresources;
import minidrive.objstore.adapter.in.s3.request.RequestBodies;
import minidrive.objstore.adapter.in.s3.xml.S3XmlRequests;
import minidrive.objstore.adapter.in.s3.xml.S3XmlResponses;
import minidrive.objstore.application.port.in.BucketUseCase;
import minidrive.objstore.application.port.in.ListObjectsUseCase;
import minidrive.objstore.application.port.in.ObjectUseCase;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.listing.ListingCursor;
import minidrive.objstore.domain.listing.ListingPage;
import minidrive.objstore.domain.listing.ListingQuery;
import minidrive.objstore.domain.object.ObjectKey;
import org.springframework.http.MediaType;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.PutMapping;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestMethod;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

/** 버킷 수준 동작: CreateBucket, HeadBucket, ListObjects(v1·v2), DeleteObjects. */
@RestController
@RequestMapping({"/{bucket}", "/{bucket}/"})
class BucketController {

    /** DeleteObjects 본문 상한: 키 1000개 × 키 최대 1 KiB 에 XML 여유. */
    private static final int MAX_DELETE_BODY = 2 * 1024 * 1024;

    private final BucketUseCase buckets;
    private final ListObjectsUseCase listing;
    private final ObjectUseCase objects;

    BucketController(BucketUseCase buckets, ListObjectsUseCase listing, ObjectUseCase objects) {
        this.buckets = buckets;
        this.listing = listing;
        this.objects = objects;
    }

    @PutMapping
    ResponseEntity<Void> create(BucketName bucket) {
        buckets.create(bucket);
        return ResponseEntity.ok().header("Location", "/" + bucket.value()).build();
    }

    @RequestMapping(method = RequestMethod.HEAD)
    ResponseEntity<Void> head(BucketName bucket) {
        if (!buckets.exists(bucket)) {
            throw new ObjstoreException(ErrorType.BUCKET_NOT_FOUND, "버킷이 없다: " + bucket);
        }
        return ResponseEntity.ok().build();
    }

    @GetMapping(params = "list-type=2")
    ResponseEntity<byte[]> listObjectsV2(
            BucketName bucket,
            @RequestParam(required = false) String prefix,
            @RequestParam(required = false) String delimiter,
            @RequestParam(name = "max-keys", defaultValue = "1000") int maxKeys,
            @RequestParam(name = "continuation-token", required = false) String continuationToken,
            @RequestParam(name = "start-after", required = false) String startAfter,
            @RequestParam(name = "encoding-type", required = false) String encodingType) {
        ListingCursor cursor = continuationToken != null
                ? ListingCursor.fromToken(continuationToken)
                : new ListingCursor.AfterKey(startAfter == null ? "" : startAfter);
        ListingQuery query = new ListingQuery(bucket, prefix, Optional.ofNullable(delimiter), cursor, maxKeys);
        ListingPage page = listing.list(query);
        return xml(S3XmlResponses.listObjectsV2(query, page, Optional.ofNullable(continuationToken),
                Optional.ofNullable(startAfter), "url".equals(encodingType)));
    }

    /**
     * ListObjects v1. rclone 의 "Other" 공급자가 기본으로 이걸 쓴다(scripts/backup.sh). 버킷의 다른 하위
     * 리소스(?acl, ?location …) 조회는 목록이 아니므로 거절한다.
     */
    @GetMapping(params = "!list-type")
    ResponseEntity<byte[]> listObjectsV1(
            BucketName bucket,
            HttpServletRequest request,
            @RequestParam(required = false) String prefix,
            @RequestParam(required = false) String delimiter,
            @RequestParam(name = "max-keys", defaultValue = "1000") int maxKeys,
            @RequestParam(required = false) String marker,
            @RequestParam(name = "encoding-type", required = false) String encodingType) {
        if (BucketSubresources.isPresent(request)) {
            throw new S3Exception(S3ErrorCode.NOT_IMPLEMENTED, "지원하지 않는 버킷 하위 리소스다");
        }
        String normalizedPrefix = prefix == null ? "" : prefix;
        ListingCursor cursor = ListingCursor.fromMarker(marker, normalizedPrefix, Optional.ofNullable(delimiter));
        ListingQuery query = new ListingQuery(bucket, normalizedPrefix, Optional.ofNullable(delimiter), cursor, maxKeys);
        return xml(S3XmlResponses.listObjectsV1(query, listing.list(query), marker == null ? "" : marker,
                "url".equals(encodingType)));
    }

    @PostMapping(params = "delete")
    ResponseEntity<byte[]> deleteObjects(BucketName bucket, HttpServletRequest request) {
        S3XmlRequests.DeleteRequest delete = S3XmlRequests.deleteRequest(RequestBodies.readSmall(request, MAX_DELETE_BODY));
        if (delete.keys().size() > 1000) {
            throw new ObjstoreException(ErrorType.INVALID_ARGUMENT, "한 번에 1000개까지 지울 수 있다");
        }
        var outcomes = objects.deleteAll(bucket, delete.keys().stream().map(ObjectKey::new).toList());
        return xml(S3XmlResponses.deleteResult(outcomes, delete.quiet()));
    }

    static ResponseEntity<byte[]> xml(byte[] body) {
        return ResponseEntity.ok().contentType(MediaType.APPLICATION_XML).body(body);
    }
}
