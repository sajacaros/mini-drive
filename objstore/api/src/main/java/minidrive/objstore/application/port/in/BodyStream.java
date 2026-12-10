package minidrive.objstore.application.port.in;

import java.io.InputStream;
import java.util.Optional;
import minidrive.objstore.domain.object.ObjectChecksum;

/**
 * 클라이언트가 보낸 본문과, 본문이 맞는지 확인할 기대값.
 *
 * @param expectedMd5Base64 Content-MD5 헤더 값(있을 때만)
 * @param expectedSha256Hex 서명에 쓰인 본문 SHA256(서명이 본문을 덮을 때만)
 * @param expectedChecksum  S3 추가 체크섬 x-amz-checksum-*(있을 때만, spec 2.3절)
 */
public record BodyStream(
        InputStream content,
        long length,
        Optional<String> expectedMd5Base64,
        Optional<String> expectedSha256Hex,
        Optional<ObjectChecksum> expectedChecksum) {

    public BodyStream(InputStream content, long length, Optional<String> expectedMd5Base64, Optional<String> expectedSha256Hex) {
        this(content, length, expectedMd5Base64, expectedSha256Hex, Optional.empty());
    }
}
