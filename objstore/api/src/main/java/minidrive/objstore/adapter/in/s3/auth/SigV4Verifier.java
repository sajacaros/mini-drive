package minidrive.objstore.adapter.in.s3.auth;

import jakarta.servlet.http.HttpServletRequest;
import java.nio.charset.StandardCharsets;
import java.security.GeneralSecurityException;
import java.security.MessageDigest;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.util.HexFormat;
import javax.crypto.Mac;
import javax.crypto.spec.SecretKeySpec;
import minidrive.objstore.adapter.in.s3.error.S3ErrorCode;
import minidrive.objstore.adapter.in.s3.error.S3Exception;

/**
 * AWS Signature Version 4 검증. 헤더 서명(boto3 의 일반 호출)과 쿼리 서명(presigned URL, nginx 경유)을
 * 모두 받는다. 리전은 가리지 않는다(서명에만 쓰이는 값이라 클라이언트가 쓴 값을 그대로 쓴다).
 */
public class SigV4Verifier {

    private static final HexFormat HEX = HexFormat.of();

    private final S3Credentials credentials;
    private final Clock clock;
    private final Duration maxClockSkew;

    public SigV4Verifier(S3Credentials credentials, Clock clock, Duration maxClockSkew) {
        this.credentials = credentials;
        this.clock = clock;
        this.maxClockSkew = maxClockSkew;
    }

    public PayloadSignature verify(HttpServletRequest request) {
        SigV4Authorization authorization = read(request);
        checkAccessKey(authorization);
        checkTime(authorization);
        String expected = signature(authorization, CanonicalRequest.of(request, authorization));
        if (!MessageDigest.isEqual(expected.getBytes(StandardCharsets.US_ASCII),
                authorization.signature().getBytes(StandardCharsets.US_ASCII))) {
            throw new S3Exception(S3ErrorCode.SIGNATURE_DOES_NOT_MATCH, "서명이 맞지 않는다");
        }
        return SigV4Authorization.UNSIGNED_PAYLOAD.equals(authorization.payloadHash())
                ? PayloadSignature.UNSIGNED
                : PayloadSignature.sha256(authorization.payloadHash());
    }

    private static SigV4Authorization read(HttpServletRequest request) {
        String header = request.getHeader("Authorization");
        if (header != null) {
            return SigV4Authorization.fromHeader(header, request);
        }
        QueryParameters query = QueryParameters.parse(request.getQueryString());
        if (query.first(SigV4Authorization.SIGNATURE_PARAMETER).isPresent()) {
            return SigV4Authorization.fromQuery(query);
        }
        throw new S3Exception(S3ErrorCode.ACCESS_DENIED, "인증 정보가 없다");
    }

    private void checkAccessKey(SigV4Authorization authorization) {
        if (!credentials.accessKey().equals(authorization.accessKey())) {
            throw new S3Exception(S3ErrorCode.INVALID_ACCESS_KEY_ID, "모르는 access key 다");
        }
        String[] scope = authorization.scope().split("/");
        if (scope.length != 4 || !authorization.amzDate().startsWith(scope[0])
                || !scope[2].equals("s3") || !scope[3].equals("aws4_request")) {
            throw new S3Exception(S3ErrorCode.AUTHORIZATION_HEADER_MALFORMED, "Credential scope 가 올바르지 않다");
        }
    }

    private void checkTime(SigV4Authorization authorization) {
        Instant now = clock.instant();
        Instant signedAt = authorization.signedAt();
        if (authorization.presigned()) {
            if (now.isAfter(signedAt.plusSeconds(authorization.expiresIn().orElseThrow()))) {
                throw new S3Exception(S3ErrorCode.ACCESS_DENIED, "presigned URL 이 만료됐다");
            }
            if (signedAt.isAfter(now.plus(maxClockSkew))) {
                throw new S3Exception(S3ErrorCode.REQUEST_TIME_TOO_SKEWED, "서명 시각이 미래다");
            }
            return;
        }
        if (Duration.between(signedAt, now).abs().compareTo(maxClockSkew) > 0) {
            throw new S3Exception(S3ErrorCode.REQUEST_TIME_TOO_SKEWED, "요청 시각과 서버 시각의 차이가 너무 크다");
        }
    }

    /** 서명 = HMAC(서명키, 서명할 문자열). 서명키는 비밀키에서 날짜→리전→서비스 순으로 파생한다. */
    private String signature(SigV4Authorization authorization, String canonicalRequest) {
        String stringToSign = String.join("\n",
                SigV4Authorization.ALGORITHM,
                authorization.amzDate(),
                authorization.scope(),
                HEX.formatHex(sha256(canonicalRequest)));
        byte[] key = ("AWS4" + credentials.secretKey()).getBytes(StandardCharsets.UTF_8);
        for (String part : authorization.scope().split("/")) {
            key = hmac(key, part);
        }
        return HEX.formatHex(hmac(key, stringToSign));
    }

    private static byte[] sha256(String value) {
        try {
            return MessageDigest.getInstance("SHA-256").digest(value.getBytes(StandardCharsets.UTF_8));
        } catch (GeneralSecurityException e) {
            throw new IllegalStateException(e);
        }
    }

    private static byte[] hmac(byte[] key, String data) {
        try {
            Mac mac = Mac.getInstance("HmacSHA256");
            mac.init(new SecretKeySpec(key, "HmacSHA256"));
            return mac.doFinal(data.getBytes(StandardCharsets.UTF_8));
        } catch (GeneralSecurityException e) {
            throw new IllegalStateException(e);
        }
    }
}
