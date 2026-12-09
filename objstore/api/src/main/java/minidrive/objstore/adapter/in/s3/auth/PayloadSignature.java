package minidrive.objstore.adapter.in.s3.auth;

import jakarta.servlet.http.HttpServletRequest;
import java.util.Optional;

/**
 * 서명이 본문을 어떻게 덮는지. 헤더 서명은 보통 본문 SHA256 을 서명에 넣고(그러면 본문을 다 받은 뒤
 * 맞는지 확인해야 한다), presigned URL 이나 UNSIGNED-PAYLOAD 는 본문을 덮지 않는다.
 */
public record PayloadSignature(Optional<String> signedSha256Hex) {

    private static final String ATTRIBUTE = PayloadSignature.class.getName();
    static final PayloadSignature UNSIGNED = new PayloadSignature(Optional.empty());

    static PayloadSignature sha256(String hex) {
        return new PayloadSignature(Optional.of(hex));
    }

    void attachTo(HttpServletRequest request) {
        request.setAttribute(ATTRIBUTE, this);
    }

    /** 인증 필터를 지난 요청이면 필터가 붙여 둔 값, 아니면 본문을 덮지 않은 것으로 본다. */
    public static PayloadSignature of(HttpServletRequest request) {
        Object value = request.getAttribute(ATTRIBUTE);
        return value instanceof PayloadSignature signature ? signature : UNSIGNED;
    }
}
