package minidrive.objstore.domain.object;

import java.nio.ByteBuffer;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.Arrays;
import java.util.Locale;
import java.util.Optional;
import java.util.zip.CRC32;
import java.util.zip.CRC32C;
import java.util.zip.Checksum;

/**
 * S3 추가 체크섬(x-amz-checksum-*) 알고리즘. 값은 다이제스트 바이트(CRC 는 빅엔디언)의 base64 다.
 * 교재 노트의 "S3 에서 MD5 는 ETag 로 남았고, 지금은 추가 체크섬으로 끝에서 끝까지 검증한다"(spec 2.3·10절).
 */
public enum ChecksumAlgorithm {
    CRC32(4),
    CRC32C(4),
    CRC64NVME(8),
    SHA1(20),
    SHA256(32);

    private final int digestLength;

    ChecksumAlgorithm(int digestLength) {
        this.digestLength = digestLength;
    }

    /** 다이제스트 바이트 수 — 받은 base64 값의 길이를 검사할 때 쓴다. */
    public int digestLength() {
        return digestLength;
    }

    /** 요청·응답 헤더 이름, 예: x-amz-checksum-crc32c */
    public String headerName() {
        return "x-amz-checksum-" + name().toLowerCase(Locale.ROOT);
    }

    /** x-amz-sdk-checksum-algorithm 값(대소문자 무시)이나 헤더 접미사로 찾는다. */
    public static Optional<ChecksumAlgorithm> of(String name) {
        return Arrays.stream(values()).filter(a -> a.name().equalsIgnoreCase(name.strip())).findFirst();
    }

    public Hasher newHasher() {
        return switch (this) {
            case CRC32 -> new CrcHasher(new CRC32(), 4);
            case CRC32C -> new CrcHasher(new CRC32C(), 4);
            case CRC64NVME -> new Crc64NvmeHasher();
            case SHA1 -> new DigestHasher("SHA-1");
            case SHA256 -> new DigestHasher("SHA-256");
        };
    }

    /** 본문을 흘려보내며 다이제스트를 계산한다. */
    public interface Hasher {
        void update(byte[] buffer, int offset, int length);

        byte[] digest();
    }

    private record CrcHasher(Checksum crc, int bytes) implements Hasher {
        @Override
        public void update(byte[] buffer, int offset, int length) {
            crc.update(buffer, offset, length);
        }

        @Override
        public byte[] digest() {
            return ByteBuffer.allocate(4).putInt((int) crc.getValue()).array();
        }
    }

    private static final class DigestHasher implements Hasher {
        private final MessageDigest digest;

        DigestHasher(String algorithm) {
            try {
                digest = MessageDigest.getInstance(algorithm);
            } catch (NoSuchAlgorithmException e) {
                throw new IllegalStateException("JDK 에 " + algorithm + " 이 없다", e);
            }
        }

        @Override
        public void update(byte[] buffer, int offset, int length) {
            digest.update(buffer, offset, length);
        }

        @Override
        public byte[] digest() {
            return digest.digest();
        }
    }

    /**
     * CRC-64/NVME(JDK 에 없다): 반사 다항식 0x9A6C9329AC4BC9B5, 초기값·끝 XOR 모두 1. 표 하나로 바이트씩 계산한다 —
     * 업로드 지연에 비해 충분히 빠르고(수백 MB/s), 쓰는 클라이언트도 드물다.
     */
    private static final class Crc64NvmeHasher implements Hasher {
        private static final long[] TABLE = table();
        private long crc = ~0L;

        private static long[] table() {
            long[] t = new long[256];
            for (int i = 0; i < 256; i++) {
                long c = i;
                for (int k = 0; k < 8; k++) {
                    c = (c & 1) != 0 ? (c >>> 1) ^ 0x9A6C9329AC4BC9B5L : c >>> 1;
                }
                t[i] = c;
            }
            return t;
        }

        @Override
        public void update(byte[] buffer, int offset, int length) {
            long c = crc;
            for (int i = offset; i < offset + length; i++) {
                c = TABLE[(int) ((c ^ buffer[i]) & 0xff)] ^ (c >>> 8);
            }
            crc = c;
        }

        @Override
        public byte[] digest() {
            return ByteBuffer.allocate(8).putLong(~crc).array();
        }
    }
}
