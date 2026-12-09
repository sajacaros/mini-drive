package minidrive.objstore.adapter.in.s3.request;

import java.nio.charset.StandardCharsets;
import minidrive.objstore.adapter.in.s3.error.S3ErrorCode;
import minidrive.objstore.adapter.in.s3.error.S3Exception;
import org.springframework.web.util.UriUtils;

/**
 * AWS 의 URI 인코딩 규칙: 예약되지 않은 문자(A-Z a-z 0-9 - _ . ~)만 그대로 두고 나머지는 %XX(대문자)로.
 * SigV4 정규 요청과 encoding-type=url 응답이 이 규칙을 쓴다.
 */
public final class AwsUriEncoder {

    private static final char[] HEX = "0123456789ABCDEF".toCharArray();

    private AwsUriEncoder() {
    }

    public static String encode(String value, boolean encodeSlash) {
        StringBuilder out = new StringBuilder(value.length() * 2);
        for (byte b : value.getBytes(StandardCharsets.UTF_8)) {
            char c = (char) (b & 0xff);
            if (isUnreserved(c) || (c == '/' && !encodeSlash)) {
                out.append(c);
            } else {
                out.append('%').append(HEX[(b >> 4) & 0x0f]).append(HEX[b & 0x0f]);
            }
        }
        return out.toString();
    }

    /** %XX 만 푼다. '+' 는 그대로 둔다(폼 인코딩이 아니다). */
    public static String decode(String value) {
        try {
            return UriUtils.decode(value, StandardCharsets.UTF_8);
        } catch (IllegalArgumentException e) {
            throw new S3Exception(S3ErrorCode.INVALID_REQUEST, "URI 인코딩이 올바르지 않다");
        }
    }

    private static boolean isUnreserved(char c) {
        return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
                || c == '-' || c == '_' || c == '.' || c == '~';
    }
}
