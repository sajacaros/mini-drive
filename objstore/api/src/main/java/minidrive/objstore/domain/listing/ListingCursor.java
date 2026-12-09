package minidrive.objstore.domain.listing;

import java.nio.charset.StandardCharsets;
import java.util.Base64;
import java.util.Optional;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;

/**
 * 목록을 어디서부터 이어 읽을지. 클라이언트에는 continuation-token(불투명 문자열)으로 나간다.
 *
 * <p>마지막으로 돌려준 것이 객체였는지 공통 접두어였는지 구분해 둔다. 공통 접두어 뒤에서 이어 읽을
 * 때는 그 접두어로 시작하는 키를 모두 건너뛰어야 하기 때문이다.
 */
public sealed interface ListingCursor {

    /** 이 값보다 큰 키부터 읽으면 된다. */
    String resumeAfter();

    /** 마지막으로 돌려준 키 또는 공통 접두어(ListObjects v1 의 NextMarker). */
    String position();

    String toToken();

    ListingCursor START = new AfterKey("");

    /** 키 바이트 순서에서 어떤 문자보다 뒤에 오는 문자(U+10FFFF). 접두어 전체를 건너뛸 때 쓴다. */
    String AFTER_ALL = new String(Character.toChars(Character.MAX_CODE_POINT));

    record AfterKey(String key) implements ListingCursor {
        @Override
        public String resumeAfter() {
            return key;
        }

        @Override
        public String position() {
            return key;
        }

        @Override
        public String toToken() {
            return encode("k:" + key);
        }
    }

    record AfterPrefix(String prefix) implements ListingCursor {
        @Override
        public String resumeAfter() {
            return prefix + AFTER_ALL;
        }

        @Override
        public String position() {
            return prefix;
        }

        @Override
        public String toToken() {
            return encode("p:" + prefix);
        }
    }

    /**
     * ListObjects v1 의 marker(평문)에서 커서를 만든다. marker 가 공통 접두어 모양(prefix 뒤 첫 구분자로
     * 끝남)이면 그 접두어 전체를 건너뛴다 — 그러지 않으면 같은 공통 접두어가 다음 페이지에 또 나온다.
     */
    static ListingCursor fromMarker(String marker, String prefix, Optional<String> delimiter) {
        if (marker == null || marker.isEmpty()) {
            return START;
        }
        boolean commonPrefixShaped = delimiter
                .filter(d -> marker.startsWith(prefix) && marker.endsWith(d)
                        && marker.indexOf(d, prefix.length()) == marker.length() - d.length())
                .isPresent();
        return commonPrefixShaped ? new AfterPrefix(marker) : new AfterKey(marker);
    }

    static ListingCursor fromToken(String token) {
        String decoded;
        try {
            decoded = new String(Base64.getUrlDecoder().decode(token), StandardCharsets.UTF_8);
        } catch (IllegalArgumentException e) {
            throw invalid();
        }
        if (decoded.startsWith("k:")) {
            return new AfterKey(decoded.substring(2));
        }
        if (decoded.startsWith("p:")) {
            return new AfterPrefix(decoded.substring(2));
        }
        throw invalid();
    }

    private static String encode(String raw) {
        return Base64.getUrlEncoder().withoutPadding().encodeToString(raw.getBytes(StandardCharsets.UTF_8));
    }

    private static ObjstoreException invalid() {
        return new ObjstoreException(ErrorType.INVALID_ARGUMENT, "continuation-token 이 올바르지 않다");
    }
}
