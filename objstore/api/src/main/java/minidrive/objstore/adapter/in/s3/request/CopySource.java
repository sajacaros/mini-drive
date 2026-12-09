package minidrive.objstore.adapter.in.s3.request;

import jakarta.servlet.http.HttpServletRequest;
import java.util.Optional;
import minidrive.objstore.adapter.in.s3.error.S3ErrorCode;
import minidrive.objstore.adapter.in.s3.error.S3Exception;
import minidrive.objstore.domain.object.ByteRange;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.VersionId;

/** x-amz-copy-source("/bucket/key" 또는 "bucket/key", URL 인코딩)와 x-amz-copy-source-range. */
public final class CopySource {

    public static final String HEADER = "x-amz-copy-source";
    private static final String RANGE_HEADER = "x-amz-copy-source-range";

    private CopySource() {
    }

    /** 복사 원본. versionId 가 없으면 최신 버전이다. */
    public record Source(ObjectLocator locator, Optional<VersionId> versionId) {
    }

    public static Source source(HttpServletRequest request) {
        String raw = request.getHeader(HEADER);
        String source = raw.startsWith("/") ? raw.substring(1) : raw;
        Optional<VersionId> versionId = Optional.empty();
        int query = source.indexOf('?');
        if (query >= 0) {
            String parameters = source.substring(query + 1);
            source = source.substring(0, query);
            for (String pair : parameters.split("&")) {
                if (pair.startsWith("versionId=")) {
                    versionId = VersionHeaders.parse(AwsUriEncoder.decode(pair.substring("versionId=".length())));
                }
            }
        }
        int slash = source.indexOf('/');
        if (slash <= 0 || slash == source.length() - 1) {
            throw new S3Exception(S3ErrorCode.INVALID_ARGUMENT, "x-amz-copy-source 형식이 올바르지 않다");
        }
        return new Source(ObjectLocator.of(
                AwsUriEncoder.decode(source.substring(0, slash)),
                AwsUriEncoder.decode(source.substring(slash + 1))), versionId);
    }

    public static Optional<ByteRange> range(HttpServletRequest request) {
        String header = request.getHeader(RANGE_HEADER);
        if (header == null) {
            return Optional.empty();
        }
        return Optional.of(ByteRange.parse(header).orElseThrow(
                () -> new S3Exception(S3ErrorCode.INVALID_ARGUMENT, "x-amz-copy-source-range 형식이 올바르지 않다")));
    }

    /** x-amz-metadata-directive 가 REPLACE 면 요청의 메타데이터를 쓴다(기본 COPY). */
    public static boolean replacesMetadata(HttpServletRequest request) {
        return "REPLACE".equalsIgnoreCase(request.getHeader("x-amz-metadata-directive"));
    }
}
