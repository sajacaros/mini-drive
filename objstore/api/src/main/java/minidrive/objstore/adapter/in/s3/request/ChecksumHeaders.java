package minidrive.objstore.adapter.in.s3.request;

import jakarta.servlet.http.HttpServletRequest;
import java.util.ArrayList;
import java.util.Base64;
import java.util.Collections;
import java.util.List;
import java.util.Locale;
import java.util.Optional;
import minidrive.objstore.adapter.in.s3.error.S3ErrorCode;
import minidrive.objstore.adapter.in.s3.error.S3Exception;
import minidrive.objstore.domain.object.ChecksumAlgorithm;
import minidrive.objstore.domain.object.ObjectChecksum;
import org.springframework.http.HttpHeaders;

/**
 * S3 추가 체크섬 헤더(spec 2.3절). PutObject·UploadPart 의 x-amz-checksum-{crc32|crc32c|crc64nvme|sha1|sha256} 를 읽고,
 * 맞으면 응답에 같은 헤더를 되돌려 준다(S3 와 같이). 거절 문구는 S3 의 것을 따른다(boto3 는 코드로 가른다).
 *
 * <p>값을 저장하지는 않는다 — GET·HEAD 의 ChecksumMode 응답은 없다(11절). 끝에 싣는 체크섬(x-amz-trailer, aws-chunked)은
 * aws-chunked 를 받지 않으므로 지원하지 않는다: boto3 는 평문 HTTP 에서는 체크섬을 헤더로 보낸다.
 */
public final class ChecksumHeaders {

    private static final String PREFIX = "x-amz-checksum-";
    /** x-amz-checksum- 로 시작하지만 체크섬 값이 아닌 헤더. */
    private static final List<String> NOT_VALUES = List.of("x-amz-checksum-type", "x-amz-checksum-mode",
            "x-amz-checksum-algorithm");
    static final String SDK_ALGORITHM = "x-amz-sdk-checksum-algorithm";
    static final String TRAILER = "x-amz-trailer";

    private ChecksumHeaders() {
    }

    /** 요청의 추가 체크섬. 없으면 비어 있다. 형식이 틀리면 InvalidRequest. */
    public static Optional<ObjectChecksum> from(HttpServletRequest request) {
        List<String> names = new ArrayList<>();
        for (String name : Collections.list(request.getHeaderNames())) {
            String lower = name.toLowerCase(Locale.ROOT);
            if (lower.startsWith(PREFIX) && !NOT_VALUES.contains(lower)) {
                names.add(lower);
            }
        }
        if (request.getHeader(TRAILER) != null) {
            throw new S3Exception(S3ErrorCode.NOT_IMPLEMENTED, "끝에 싣는 체크섬(x-amz-trailer)은 지원하지 않는다");
        }
        Optional<String> sdk = Optional.ofNullable(request.getHeader(SDK_ALGORITHM)).map(String::strip);
        if (names.size() > 1) {
            throw invalid("Expecting a single x-amz-checksum- header. Multiple checksum Types are not allowed.");
        }
        if (names.isEmpty()) {
            if (sdk.isPresent()) {
                throw invalid("x-amz-sdk-checksum-algorithm specified, but no corresponding x-amz-checksum-* or "
                        + "x-amz-trailer headers were found.");
            }
            return Optional.empty();
        }
        String name = names.getFirst();
        ChecksumAlgorithm algorithm = ChecksumAlgorithm.of(name.substring(PREFIX.length()))
                .orElseThrow(() -> invalid("지원하지 않는 체크섬 알고리즘이다: " + name));
        if (sdk.isPresent() && ChecksumAlgorithm.of(sdk.get()).filter(algorithm::equals).isEmpty()) {
            throw invalid("Value for x-amz-sdk-checksum-algorithm header is invalid.");
        }
        String value = request.getHeader(name).strip();
        if (!validBase64(value, algorithm.digestLength())) {
            throw invalid("Value for " + name + " header is invalid.");
        }
        return Optional.of(new ObjectChecksum(algorithm, value));
    }

    /** 검증을 통과한 체크섬을 응답 헤더로 되돌려 준다(S3 PutObject·UploadPart 응답과 같이). */
    public static void echo(Optional<ObjectChecksum> checksum, HttpHeaders headers) {
        checksum.ifPresent(c -> headers.set(c.algorithm().headerName(), c.base64()));
    }

    private static boolean validBase64(String value, int digestLength) {
        try {
            return Base64.getDecoder().decode(value).length == digestLength;
        } catch (IllegalArgumentException e) {
            return false;
        }
    }

    private static S3Exception invalid(String message) {
        return new S3Exception(S3ErrorCode.INVALID_REQUEST, message);
    }
}
