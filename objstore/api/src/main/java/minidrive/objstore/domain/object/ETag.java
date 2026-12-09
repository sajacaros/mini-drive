package minidrive.objstore.domain.object;

import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.HexFormat;
import java.util.List;

/**
 * 객체·파트의 ETag. 값은 따옴표 없이 갖고, HTTP 로 나갈 때만 따옴표를 붙인다.
 *
 * <ul>
 *   <li>단일 PUT: 본문 MD5(hex)</li>
 *   <li>멀티파트: md5(각 파트 MD5 바이너리를 이어 붙인 것) + "-" + 파트 수 — S3 와 같은 규칙</li>
 * </ul>
 */
public record ETag(String value) {

    private static final HexFormat HEX = HexFormat.of();

    public static ETag fromMd5(byte[] md5) {
        return new ETag(HEX.formatHex(md5));
    }

    /** 따옴표가 있든 없든 받아들인다(클라이언트가 CompleteMultipartUpload 에 어느 쪽이든 보낸다). */
    public static ETag parse(String raw) {
        String trimmed = raw.strip();
        if (trimmed.length() >= 2 && trimmed.startsWith("\"") && trimmed.endsWith("\"")) {
            trimmed = trimmed.substring(1, trimmed.length() - 1);
        }
        return new ETag(trimmed);
    }

    public static ETag ofMultipart(List<ETag> partETags) {
        MessageDigest md5 = newMd5();
        for (ETag part : partETags) {
            md5.update(HEX.parseHex(part.md5Hex()));
        }
        return new ETag(HEX.formatHex(md5.digest()) + "-" + partETags.size());
    }

    /**
     * 바이트를 읽지 않고 만든 ETag(UploadPartCopy 용). 같은 원본·같은 범위면 같은 값이 나온다.
     * 내용 MD5 가 아니라는 점만 다르고, 파트 ETag 의 쓰임(완료 요청과 대조)에는 충분하다.
     */
    public static ETag derived(String seed) {
        return fromMd5(newMd5().digest(seed.getBytes(StandardCharsets.UTF_8)));
    }

    public String quoted() {
        return "\"" + value + "\"";
    }

    /** 멀티파트 ETag 를 만들 때 쓰는 MD5 부분. 파트 ETag 는 "-N" 이 붙지 않은 MD5 hex 다. */
    private String md5Hex() {
        int dash = value.indexOf('-');
        return dash < 0 ? value : value.substring(0, dash);
    }

    public static MessageDigest newMd5() {
        try {
            return MessageDigest.getInstance("MD5");
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException("JDK 에 MD5 가 없다", e);
        }
    }
}
