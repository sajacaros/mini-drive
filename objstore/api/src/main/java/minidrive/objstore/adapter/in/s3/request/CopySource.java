package minidrive.objstore.adapter.in.s3.request;

import jakarta.servlet.http.HttpServletRequest;
import java.util.Optional;
import minidrive.objstore.adapter.in.s3.error.S3ErrorCode;
import minidrive.objstore.adapter.in.s3.error.S3Exception;
import minidrive.objstore.domain.object.ByteRange;
import minidrive.objstore.domain.object.ObjectLocator;

/** x-amz-copy-source("/bucket/key" 또는 "bucket/key", URL 인코딩)와 x-amz-copy-source-range. */
public final class CopySource {

    public static final String HEADER = "x-amz-copy-source";
    private static final String RANGE_HEADER = "x-amz-copy-source-range";

    private CopySource() {
    }

    public static ObjectLocator locator(HttpServletRequest request) {
        String raw = request.getHeader(HEADER);
        String source = raw.startsWith("/") ? raw.substring(1) : raw;
        int query = source.indexOf('?');
        if (query >= 0) {
            source = source.substring(0, query); // versionId 는 버전을 끈 1차에선 의미가 없다
        }
        int slash = source.indexOf('/');
        if (slash <= 0 || slash == source.length() - 1) {
            throw new S3Exception(S3ErrorCode.INVALID_ARGUMENT, "x-amz-copy-source 형식이 올바르지 않다");
        }
        return ObjectLocator.of(
                AwsUriEncoder.decode(source.substring(0, slash)),
                AwsUriEncoder.decode(source.substring(slash + 1)));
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
