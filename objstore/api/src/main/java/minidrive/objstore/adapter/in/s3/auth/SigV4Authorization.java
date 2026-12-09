package minidrive.objstore.adapter.in.s3.auth;

import jakarta.servlet.http.HttpServletRequest;
import java.time.Instant;
import java.time.ZoneOffset;
import java.time.format.DateTimeFormatter;
import java.time.format.DateTimeParseException;
import java.util.Arrays;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import minidrive.objstore.adapter.in.s3.error.S3ErrorCode;
import minidrive.objstore.adapter.in.s3.error.S3Exception;

/**
 * 요청에 실린 SigV4 서명 정보. Authorization 헤더 또는 presigned URL 쿼리에서 읽는다.
 *
 * @param scope         "날짜/리전/서비스/aws4_request"
 * @param payloadHash   정규 요청 마지막 줄에 들어간 값(본문 SHA256 hex 또는 UNSIGNED-PAYLOAD)
 * @param expiresIn     presigned URL 의 유효 시간(초). 헤더 서명이면 비어 있다.
 */
record SigV4Authorization(
        String accessKey,
        String scope,
        List<String> signedHeaders,
        String signature,
        Instant signedAt,
        String amzDate,
        String payloadHash,
        Optional<Long> expiresIn) {

    static final String ALGORITHM = "AWS4-HMAC-SHA256";
    static final String UNSIGNED_PAYLOAD = "UNSIGNED-PAYLOAD";
    static final String SIGNATURE_PARAMETER = "X-Amz-Signature";
    private static final DateTimeFormatter AMZ_DATE = DateTimeFormatter.ofPattern("yyyyMMdd'T'HHmmss'Z'")
            .withZone(ZoneOffset.UTC);

    boolean presigned() {
        return expiresIn.isPresent();
    }

    /** Authorization: AWS4-HMAC-SHA256 Credential=AK/scope, SignedHeaders=a;b, Signature=hex */
    static SigV4Authorization fromHeader(String header, HttpServletRequest request) {
        if (!header.startsWith(ALGORITHM + " ")) {
            throw headerMalformed("지원하지 않는 서명 방식이다(SigV4 만 지원)");
        }
        Map<String, String> fields = new HashMap<>();
        for (String part : header.substring(ALGORITHM.length() + 1).split(",")) {
            int eq = part.indexOf('=');
            if (eq > 0) {
                fields.put(part.substring(0, eq).strip(), part.substring(eq + 1).strip());
            }
        }
        String credential = require(fields.get("Credential"), S3ErrorCode.AUTHORIZATION_HEADER_MALFORMED);
        String amzDate = require(request.getHeader("x-amz-date"), S3ErrorCode.AUTHORIZATION_HEADER_MALFORMED);
        String payloadHash = require(request.getHeader("x-amz-content-sha256"), S3ErrorCode.INVALID_REQUEST);
        if (payloadHash.startsWith("STREAMING-")) {
            throw new S3Exception(S3ErrorCode.NOT_IMPLEMENTED, "aws-chunked 스트리밍 서명은 지원하지 않는다");
        }
        int slash = credential.indexOf('/');
        if (slash <= 0) {
            throw headerMalformed("Credential 형식이 올바르지 않다");
        }
        return new SigV4Authorization(
                credential.substring(0, slash),
                credential.substring(slash + 1),
                Arrays.asList(require(fields.get("SignedHeaders"), S3ErrorCode.AUTHORIZATION_HEADER_MALFORMED).split(";")),
                require(fields.get("Signature"), S3ErrorCode.AUTHORIZATION_HEADER_MALFORMED),
                parseAmzDate(amzDate, S3ErrorCode.AUTHORIZATION_HEADER_MALFORMED),
                amzDate,
                payloadHash,
                Optional.empty());
    }

    /** presigned URL: X-Amz-Algorithm, X-Amz-Credential, X-Amz-Date, X-Amz-Expires, X-Amz-SignedHeaders, X-Amz-Signature */
    static SigV4Authorization fromQuery(QueryParameters query) {
        S3ErrorCode malformed = S3ErrorCode.AUTHORIZATION_QUERY_PARAMETERS_ERROR;
        if (!ALGORITHM.equals(query.first("X-Amz-Algorithm").orElse(""))) {
            throw new S3Exception(malformed, "X-Amz-Algorithm 은 " + ALGORITHM + " 이어야 한다");
        }
        String credential = require(query.first("X-Amz-Credential").orElse(null), malformed);
        String amzDate = require(query.first("X-Amz-Date").orElse(null), malformed);
        long expires = parseExpires(require(query.first("X-Amz-Expires").orElse(null), malformed));
        int slash = credential.indexOf('/');
        if (slash <= 0) {
            throw new S3Exception(malformed, "X-Amz-Credential 형식이 올바르지 않다");
        }
        return new SigV4Authorization(
                credential.substring(0, slash),
                credential.substring(slash + 1),
                Arrays.asList(require(query.first("X-Amz-SignedHeaders").orElse(null), malformed).split(";")),
                require(query.first(SIGNATURE_PARAMETER).orElse(null), malformed),
                parseAmzDate(amzDate, malformed),
                amzDate,
                UNSIGNED_PAYLOAD,
                Optional.of(expires));
    }

    private static long parseExpires(String value) {
        try {
            long seconds = Long.parseLong(value);
            if (seconds < 1 || seconds > 604_800) {
                throw new NumberFormatException();
            }
            return seconds;
        } catch (NumberFormatException e) {
            throw new S3Exception(S3ErrorCode.AUTHORIZATION_QUERY_PARAMETERS_ERROR, "X-Amz-Expires 는 1~604800 초여야 한다");
        }
    }

    private static Instant parseAmzDate(String value, S3ErrorCode malformed) {
        try {
            return Instant.from(AMZ_DATE.parse(value));
        } catch (DateTimeParseException e) {
            throw new S3Exception(malformed, "서명 시각 형식이 올바르지 않다: " + value);
        }
    }

    private static String require(String value, S3ErrorCode code) {
        if (value == null || value.isBlank()) {
            throw new S3Exception(code, "서명 정보가 빠졌다");
        }
        return value;
    }

    private static S3Exception headerMalformed(String message) {
        return new S3Exception(S3ErrorCode.AUTHORIZATION_HEADER_MALFORMED, message);
    }
}
