package minidrive.objstore.adapter.in.s3.request;

import jakarta.servlet.http.HttpServletRequest;
import java.io.IOException;
import java.io.InputStream;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.Base64;
import java.util.HexFormat;
import java.util.Optional;
import minidrive.objstore.adapter.in.s3.auth.PayloadSignature;
import minidrive.objstore.adapter.in.s3.error.S3ErrorCode;
import minidrive.objstore.adapter.in.s3.error.S3Exception;
import minidrive.objstore.application.port.in.BodyStream;
import minidrive.objstore.domain.object.ChecksumAlgorithm;
import minidrive.objstore.domain.object.ETag;
import minidrive.objstore.domain.object.ObjectChecksum;

/** 요청 본문을 유스케이스가 받는 형태로 바꾼다. 본문 무결성 기대값(Content-MD5·서명 해시)을 함께 싣는다. */
public final class RequestBodies {

    private RequestBodies() {
    }

    /** 객체·파트 데이터처럼 큰 본문. 읽지 않고 스트림째 넘긴다. */
    public static BodyStream stream(HttpServletRequest request) {
        long length = request.getContentLengthLong();
        if (length < 0) {
            throw new S3Exception(S3ErrorCode.MISSING_CONTENT_LENGTH, "Content-Length 가 필요하다");
        }
        try {
            return new BodyStream(request.getInputStream(), length, contentMd5(request),
                    PayloadSignature.of(request).signedSha256Hex(), ChecksumHeaders.from(request));
        } catch (IOException e) {
            throw new S3Exception(S3ErrorCode.INCOMPLETE_BODY, "본문을 읽을 수 없다");
        }
    }

    /** XML 요청처럼 작은 본문. 다 읽고 무결성까지 확인한다. */
    public static byte[] readSmall(HttpServletRequest request, int maxBytes) {
        byte[] body;
        try (InputStream in = request.getInputStream()) {
            body = in.readNBytes(maxBytes + 1);
        } catch (IOException e) {
            throw new S3Exception(S3ErrorCode.INCOMPLETE_BODY, "본문을 읽을 수 없다");
        }
        if (body.length > maxBytes) {
            throw new S3Exception(S3ErrorCode.MALFORMED_XML, "본문이 너무 크다");
        }
        Optional<String> md5 = contentMd5(request);
        if (md5.isPresent() && !md5.get().equals(Base64.getEncoder().encodeToString(ETag.newMd5().digest(body)))) {
            throw new S3Exception(S3ErrorCode.BAD_DIGEST, "Content-MD5 가 본문과 다르다");
        }
        Optional<ObjectChecksum> checksum = ChecksumHeaders.from(request); // DeleteObjects 는 boto3 가 CRC32 를 싣는다
        if (checksum.isPresent()) {
            ChecksumAlgorithm.Hasher hasher = checksum.get().algorithm().newHasher();
            hasher.update(body, 0, body.length);
            if (!checksum.get().matches(hasher.digest())) {
                throw new S3Exception(S3ErrorCode.BAD_DIGEST, "The %s you specified did not match the calculated checksum."
                        .formatted(checksum.get().algorithm().name()));
            }
        }
        Optional<String> sha256 = PayloadSignature.of(request).signedSha256Hex();
        if (sha256.isPresent() && !sha256.get().equalsIgnoreCase(HexFormat.of().formatHex(sha256(body)))) {
            throw new S3Exception(S3ErrorCode.X_AMZ_CONTENT_SHA256_MISMATCH, "x-amz-content-sha256 이 본문과 다르다");
        }
        return body;
    }

    private static Optional<String> contentMd5(HttpServletRequest request) {
        return Optional.ofNullable(request.getHeader("Content-MD5")).map(String::strip);
    }

    private static byte[] sha256(byte[] body) {
        try {
            return MessageDigest.getInstance("SHA-256").digest(body);
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }
}
