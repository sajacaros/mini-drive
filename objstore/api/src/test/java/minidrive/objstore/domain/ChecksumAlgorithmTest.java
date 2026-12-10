package minidrive.objstore.domain;

import static org.assertj.core.api.Assertions.assertThat;

import java.nio.charset.StandardCharsets;
import java.util.Base64;
import java.util.HexFormat;
import minidrive.objstore.domain.object.ChecksumAlgorithm;
import minidrive.objstore.domain.object.ObjectChecksum;
import org.junit.jupiter.api.Test;

class ChecksumAlgorithmTest {

    private static final byte[] CHECK = "123456789".getBytes(StandardCharsets.US_ASCII);

    private static String hex(ChecksumAlgorithm algorithm, byte[] data) {
        ChecksumAlgorithm.Hasher hasher = algorithm.newHasher();
        hasher.update(data, 0, 4);
        hasher.update(data, 4, data.length - 4); // 나눠 흘려도 같은 값
        return HexFormat.of().formatHex(hasher.digest());
    }

    @Test
    void 표준_검사값과_같다() {
        // "123456789" 의 표준 검사값(CRC 카탈로그) — CRC 는 빅엔디언 바이트로 둔다
        assertThat(hex(ChecksumAlgorithm.CRC32, CHECK)).isEqualTo("cbf43926");
        assertThat(hex(ChecksumAlgorithm.CRC32C, CHECK)).isEqualTo("e3069283");
        assertThat(hex(ChecksumAlgorithm.CRC64NVME, CHECK)).isEqualTo("ae8b14860a799888");
        assertThat(hex(ChecksumAlgorithm.SHA1, CHECK)).isEqualTo("f7c3bc1d808e04732adf679965ccc34ca7ae3441");
        assertThat(hex(ChecksumAlgorithm.SHA256, CHECK))
                .isEqualTo("15e2b0d3c33891ebb0f1ef609ec419420c20e320ce94c65fbc8c3312448eb225");
    }

    @Test
    void 헤더_이름과_base64_비교() {
        assertThat(ChecksumAlgorithm.CRC64NVME.headerName()).isEqualTo("x-amz-checksum-crc64nvme");
        assertThat(ChecksumAlgorithm.of("crc32C")).contains(ChecksumAlgorithm.CRC32C);
        assertThat(ChecksumAlgorithm.of("md5")).isEmpty();
        ObjectChecksum crc = new ObjectChecksum(ChecksumAlgorithm.CRC32C,
                Base64.getEncoder().encodeToString(HexFormat.of().parseHex("e3069283")));
        assertThat(crc.matches(HexFormat.of().parseHex("e3069283"))).isTrue();
        assertThat(crc.matches(HexFormat.of().parseHex("e3069284"))).isFalse();
    }
}
