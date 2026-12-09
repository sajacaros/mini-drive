package minidrive.objstore.application.port.in;

import java.io.InputStream;
import java.util.Optional;

/**
 * 클라이언트가 보낸 본문과, 본문이 맞는지 확인할 기대값.
 *
 * @param expectedMd5Base64 Content-MD5 헤더 값(있을 때만)
 * @param expectedSha256Hex 서명에 쓰인 본문 SHA256(서명이 본문을 덮을 때만)
 */
public record BodyStream(
        InputStream content,
        long length,
        Optional<String> expectedMd5Base64,
        Optional<String> expectedSha256Hex) {
}
