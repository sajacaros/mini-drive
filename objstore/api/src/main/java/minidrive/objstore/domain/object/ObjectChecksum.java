package minidrive.objstore.domain.object;

import java.util.Base64;

/**
 * 클라이언트가 보낸 추가 체크섬 하나(x-amz-checksum-{algorithm}: base64). 본문과 맞는지는 받으면서 계산해 비교한다.
 *
 * @param base64 다이제스트 바이트의 base64(헤더 값 그대로)
 */
public record ObjectChecksum(ChecksumAlgorithm algorithm, String base64) {

    /** 계산한 다이제스트가 이 값과 같은가. */
    public boolean matches(byte[] digest) {
        return base64.equals(Base64.getEncoder().encodeToString(digest));
    }
}
