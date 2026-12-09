package minidrive.objstore.adapter.in.s3.xml;

import java.util.List;
import java.util.Optional;
import java.util.function.UnaryOperator;
import minidrive.objstore.adapter.in.s3.request.AwsUriEncoder;
import minidrive.objstore.application.port.in.MultipartUseCase.PartsPage;
import minidrive.objstore.application.port.in.ObjectUseCase.DeleteOutcome;
import minidrive.objstore.application.port.in.ObjectUseCase.DeleteResult;
import minidrive.objstore.domain.bucket.VersioningStatus;
import minidrive.objstore.domain.listing.VersionEntry;
import minidrive.objstore.domain.listing.VersionListing;
import minidrive.objstore.domain.listing.ListingPage;
import minidrive.objstore.domain.listing.ListingQuery;
import minidrive.objstore.domain.multipart.MultipartUpload;
import minidrive.objstore.domain.multipart.Part;
import minidrive.objstore.domain.multipart.UploadId;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectSummary;
import minidrive.objstore.domain.object.StoredObject;

/** S3 응답 본문(XML). 요소 이름·순서는 S3 API 문서를 따른다. */
public final class S3XmlResponses {

    private S3XmlResponses() {
    }

    public static byte[] error(String code, String message, String resource, String requestId) {
        return XmlDocument.plain("Error")
                .element("Code", code)
                .element("Message", message)
                .element("Resource", resource)
                .element("RequestId", requestId)
                .toBytes();
    }

    /**
     * @param urlEncoded encoding-type=url 요청이면 키·접두어를 URL 인코딩해 보낸다(boto3 는 기본으로
     *                   이렇게 요청하고 받은 값을 디코딩한다).
     */
    public static byte[] listObjectsV2(ListingQuery query, ListingPage page, Optional<String> continuationToken,
                                       Optional<String> startAfter, boolean urlEncoded) {
        UnaryOperator<String> encode = urlEncoded ? value -> AwsUriEncoder.encode(value, false) : UnaryOperator.identity();
        XmlDocument xml = XmlDocument.s3("ListBucketResult")
                .element("Name", query.bucket().value())
                .element("Prefix", encode.apply(query.prefix()));
        query.delimiter().ifPresent(d -> xml.element("Delimiter", encode.apply(d)));
        xml.element("MaxKeys", query.maxKeys())
                .element("KeyCount", page.keyCount())
                .element("IsTruncated", page.truncated());
        if (urlEncoded) {
            xml.element("EncodingType", "url");
        }
        continuationToken.ifPresent(token -> xml.element("ContinuationToken", token));
        page.next().ifPresent(next -> xml.element("NextContinuationToken", next.toToken()));
        startAfter.ifPresent(after -> xml.element("StartAfter", encode.apply(after)));
        writeEntries(xml, page, encode);
        return xml.toBytes();
    }

    /** ListObjects v1. 이어 읽기 위치는 불투명 토큰이 아니라 평문 marker 다. */
    public static byte[] listObjectsV1(ListingQuery query, ListingPage page, String marker, boolean urlEncoded) {
        UnaryOperator<String> encode = urlEncoded ? value -> AwsUriEncoder.encode(value, false) : UnaryOperator.identity();
        XmlDocument xml = XmlDocument.s3("ListBucketResult")
                .element("Name", query.bucket().value())
                .element("Prefix", encode.apply(query.prefix()))
                .element("Marker", encode.apply(marker));
        page.next().ifPresent(next -> xml.element("NextMarker", encode.apply(next.position())));
        query.delimiter().ifPresent(d -> xml.element("Delimiter", encode.apply(d)));
        xml.element("MaxKeys", query.maxKeys()).element("IsTruncated", page.truncated());
        if (urlEncoded) {
            xml.element("EncodingType", "url");
        }
        writeEntries(xml, page, encode);
        return xml.toBytes();
    }

    private static void writeEntries(XmlDocument xml, ListingPage page, UnaryOperator<String> encode) {
        for (ObjectSummary object : page.objects()) {
            xml.start("Contents")
                    .element("Key", encode.apply(object.key().value()))
                    .element("LastModified", S3Time.xml(object.lastModified()))
                    .element("ETag", object.etag().quoted())
                    .element("Size", object.size())
                    .element("StorageClass", "STANDARD")
                    .end();
        }
        for (String prefix : page.commonPrefixes()) {
            xml.start("CommonPrefixes").element("Prefix", encode.apply(prefix)).end();
        }
    }

    public static byte[] copyObjectResult(StoredObject copied) {
        return XmlDocument.s3("CopyObjectResult")
                .element("LastModified", S3Time.xml(copied.lastModified()))
                .element("ETag", copied.etag().quoted())
                .toBytes();
    }

    public static byte[] copyPartResult(Part part) {
        return XmlDocument.s3("CopyPartResult")
                .element("LastModified", S3Time.xml(part.lastModified()))
                .element("ETag", part.etag().quoted())
                .toBytes();
    }

    public static byte[] initiateMultipartUpload(MultipartUpload upload) {
        return XmlDocument.s3("InitiateMultipartUploadResult")
                .element("Bucket", upload.target().bucket().value())
                .element("Key", upload.target().key().value())
                .element("UploadId", upload.id().value())
                .toBytes();
    }

    public static byte[] completeMultipartUpload(StoredObject object) {
        ObjectLocator locator = object.locator();
        return XmlDocument.s3("CompleteMultipartUploadResult")
                .element("Location", "/" + locator.bucket().value() + "/" + AwsUriEncoder.encode(locator.key().value(), false))
                .element("Bucket", locator.bucket().value())
                .element("Key", locator.key().value())
                .element("ETag", object.etag().quoted())
                .toBytes();
    }

    public static byte[] listParts(ObjectLocator target, UploadId uploadId, int partNumberMarker, int maxParts,
                                   PartsPage page) {
        XmlDocument xml = XmlDocument.s3("ListPartsResult")
                .element("Bucket", target.bucket().value())
                .element("Key", target.key().value())
                .element("UploadId", uploadId.value())
                .element("PartNumberMarker", partNumberMarker);
        page.nextMarker().ifPresent(next -> xml.element("NextPartNumberMarker", next));
        xml.element("MaxParts", maxParts)
                .element("IsTruncated", page.nextMarker().isPresent())
                .element("StorageClass", "STANDARD");
        for (Part part : page.parts()) {
            xml.start("Part")
                    .element("PartNumber", part.number().value())
                    .element("LastModified", S3Time.xml(part.lastModified()))
                    .element("ETag", part.etag().quoted())
                    .element("Size", part.size())
                    .end();
        }
        return xml.toBytes();
    }

    /** quiet 이면 실패한 것만 적는다. 버전 관련 필드는 버전이 있을 때만 적는다. */
    public static byte[] deleteResult(List<DeleteOutcome> outcomes, boolean quiet) {
        XmlDocument xml = XmlDocument.s3("DeleteResult");
        for (DeleteOutcome outcome : outcomes) {
            String key = outcome.target().key().value();
            if (outcome.failure().isPresent()) {
                xml.start("Error").element("Key", key);
                outcome.target().versionId().ifPresent(v -> xml.element("VersionId", v.value()));
                xml.element("Code", "InternalError").element("Message", outcome.failure().get()).end();
            } else if (!quiet) {
                DeleteResult result = outcome.result().orElseThrow();
                xml.start("Deleted").element("Key", key);
                outcome.target().versionId().ifPresent(v -> xml.element("VersionId", v.value()));
                if (result.deleteMarker()) {
                    xml.element("DeleteMarker", true);
                    if (outcome.target().versionId().isEmpty()) {
                        result.versionId().ifPresent(v -> xml.element("DeleteMarkerVersionId", v.value()));
                    }
                }
                xml.end();
            }
        }
        return xml.toBytes();
    }

    /** GetBucketVersioning. 한 번도 켜지 않은 버킷은 Status 가 없다. */
    public static byte[] versioningConfiguration(VersioningStatus status) {
        XmlDocument xml = XmlDocument.s3("VersioningConfiguration");
        switch (status) {
            case ENABLED -> xml.element("Status", "Enabled");
            case SUSPENDED -> xml.element("Status", "Suspended");
            case UNVERSIONED -> {
            }
        }
        return xml.toBytes();
    }

    /** ListObjectVersions. Version 과 DeleteMarker 를 순서대로 섞어 적는다. */
    public static byte[] listVersions(VersionListing.Query query, VersionListing.Page page,
                                      String keyMarker, String versionIdMarker) {
        XmlDocument xml = XmlDocument.s3("ListVersionsResult")
                .element("Name", query.bucket().value())
                .element("Prefix", query.prefix())
                .element("KeyMarker", keyMarker)
                .element("VersionIdMarker", versionIdMarker);
        page.next().ifPresent(next -> {
            xml.element("NextKeyMarker", next.key());
            next.versionId().ifPresent(v -> xml.element("NextVersionIdMarker", v.value()));
        });
        xml.element("MaxKeys", query.maxKeys()).element("IsTruncated", page.next().isPresent());
        for (VersionEntry entry : page.entries()) {
            if (entry.deleteMarker()) {
                xml.start("DeleteMarker")
                        .element("Key", entry.key().value())
                        .element("VersionId", entry.versionId().value())
                        .element("IsLatest", entry.latest())
                        .element("LastModified", S3Time.xml(entry.lastModified()))
                        .end();
            } else {
                xml.start("Version")
                        .element("Key", entry.key().value())
                        .element("VersionId", entry.versionId().value())
                        .element("IsLatest", entry.latest())
                        .element("LastModified", S3Time.xml(entry.lastModified()))
                        .element("ETag", entry.etag().quoted())
                        .element("Size", entry.size())
                        .element("StorageClass", "STANDARD")
                        .end();
            }
        }
        return xml.toBytes();
    }
}
