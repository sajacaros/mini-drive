package minidrive.objstore.application.service;

import java.io.FilterInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.nio.ByteBuffer;
import java.security.DigestInputStream;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.ArrayList;
import java.util.Base64;
import java.util.HexFormat;
import java.util.List;
import java.util.Optional;
import java.util.function.Supplier;
import minidrive.objstore.application.port.in.BodyStream;
import minidrive.objstore.application.port.out.BlobStore;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.object.BlobId;
import minidrive.objstore.domain.object.ChecksumAlgorithm;
import minidrive.objstore.domain.object.ObjectChecksum;
import minidrive.objstore.domain.object.ETag;
import minidrive.objstore.domain.object.Segment;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.stereotype.Component;

/**
 * 클라이언트 본문을 데이터 노드로 흘려보내며 검증용 값을 계산한다(spec 2.3절).
 *
 * <ul>
 *   <li>MD5 — ETag(S3 호환). Content-MD5 가 오면 대조</li>
 *   <li>SHA256 — 서명이 본문 해시를 덮을 때만(UNSIGNED-PAYLOAD·presigned 는 비교할 값이 없다)</li>
 *   <li>S3 추가 체크섬(x-amz-checksum-crc32·crc32c·crc64nvme·sha1·sha256) — 오면 그 알고리즘으로 계산해 대조(BadDigest)</li>
 *   <li>CRC32C — 늘. 데이터 노드가 받은 바이트의 CRC32C(디스크에 쓴 needle 의 값)와 대조해 API → 노드 전송 중 손상을 잡는다
 *       (교재 "프로세스 경계마다 체크섬"). 클라이언트가 crc32c 를 보냈으면 같은 값이 클라이언트 → API → 디스크로 이어진다</li>
 * </ul>
 * 기대값과 다르면 방금 쓴 blob 을 지우고 거절한다 — 메타데이터를 쓰기 전이므로 아무도 그 blob 을 모른다.
 */
@Component
class BlobWriter {

    /** blob 하나의 상한. S3 의 PutObject·UploadPart 상한과 같다. */
    static final long MAX_BLOB_SIZE = 5L * 1024 * 1024 * 1024;

    private static final Logger log = LoggerFactory.getLogger(BlobWriter.class);

    private final BlobStore blobStore;
    private final Supplier<MessageDigest> sha256Factory;

    @Autowired
    BlobWriter(BlobStore blobStore) {
        this(blobStore, BlobWriter::newSha256);
    }

    /** 테스트용: SHA256 을 언제 계산하는지 센다. */
    BlobWriter(BlobStore blobStore, Supplier<MessageDigest> sha256Factory) {
        this.blobStore = blobStore;
        this.sha256Factory = sha256Factory;
    }

    record WrittenBlob(Segment segment, ETag etag) {
    }

    WrittenBlob write(BodyStream body) {
        if (body.length() > MAX_BLOB_SIZE) {
            throw new ObjstoreException(ErrorType.ENTITY_TOO_LARGE, "한 번에 올릴 수 있는 크기(5 GiB)를 넘는다");
        }
        MessageDigest md5 = ETag.newMd5();
        Optional<MessageDigest> sha256 = body.expectedSha256Hex().map(expected -> sha256Factory.get());
        ChecksumAlgorithm.Hasher crc32c = ChecksumAlgorithm.CRC32C.newHasher();
        Optional<ChecksumAlgorithm.Hasher> requested = body.expectedChecksum()
                .map(c -> c.algorithm() == ChecksumAlgorithm.CRC32C ? crc32c : c.algorithm().newHasher());
        InputStream digested = new DigestInputStream(body.content(), md5);
        if (sha256.isPresent()) {
            digested = new DigestInputStream(digested, sha256.get());
        }
        List<ChecksumAlgorithm.Hasher> hashers = new ArrayList<>(List.of(crc32c));
        requested.filter(h -> h != crc32c).ifPresent(hashers::add);
        CountingInputStream counted = new CountingInputStream(new HashingInputStream(digested, hashers));

        BlobId blobId;
        BlobStore.PutResult stored;
        try {
            stored = blobStore.put(counted, body.length());
            blobId = stored.id();
        } catch (ObjstoreException e) {
            // 클라이언트 본문이 정말 일찍 끝났을 때만 클라이언트 탓(400)이다. 저장소가 다 읽기 전에 실패했으면
            // 저장소 탓(503) 그대로 둔다 — 그래야 S3 클라이언트가 다시 시도한다.
            if (counted.endedEarly(body.length())) {
                throw new ObjstoreException(ErrorType.INCOMPLETE_BODY,
                        "본문이 Content-Length(%d)보다 짧다".formatted(body.length()), e);
            }
            throw e;
        }

        long sentCrc32c = Integer.toUnsignedLong(ByteBuffer.wrap(crc32c.digest()).getInt());
        if (stored.crc32c().isPresent() && stored.crc32c().getAsLong() != sentCrc32c) {
            blobStore.delete(blobId);
            log.error("데이터 노드가 받은 바이트의 CRC32C({})가 보낸 바이트의 CRC32C({})와 다르다 — 전송 중 손상, blob {} 을 지웠다",
                    stored.crc32c().getAsLong(), sentCrc32c, blobId);
            throw new ObjstoreException(ErrorType.STORAGE_UNAVAILABLE, "데이터 노드로 보내는 중 본문이 손상됐다");
        }
        byte[] md5Digest = md5.digest();
        if (body.expectedMd5Base64().filter(expected -> !expected.equals(Base64.getEncoder().encodeToString(md5Digest))).isPresent()) {
            blobStore.delete(blobId);
            throw new ObjstoreException(ErrorType.CONTENT_MD5_MISMATCH, "Content-MD5 가 본문과 다르다");
        }
        if (body.expectedChecksum().isPresent()) {
            ObjectChecksum expected = body.expectedChecksum().get();
            byte[] digest = expected.algorithm() == ChecksumAlgorithm.CRC32C
                    ? ByteBuffer.allocate(4).putInt((int) sentCrc32c).array()
                    : requested.orElseThrow().digest();
            if (!expected.matches(digest)) {
                blobStore.delete(blobId);
                // S3 와 같은 문구(BadDigest)
                throw new ObjstoreException(ErrorType.CHECKSUM_MISMATCH,
                        "The %s you specified did not match the calculated checksum.".formatted(expected.algorithm().name()));
            }
        }
        if (sha256.isPresent()
                && !body.expectedSha256Hex().orElseThrow().equalsIgnoreCase(HexFormat.of().formatHex(sha256.get().digest()))) {
            blobStore.delete(blobId);
            throw new ObjstoreException(ErrorType.CONTENT_SHA256_MISMATCH, "x-amz-content-sha256 이 본문과 다르다");
        }
        return new WrittenBlob(Segment.wholeBlob(blobId, body.length()), ETag.fromMd5(md5Digest));
    }

    private static MessageDigest newSha256() {
        try {
            return MessageDigest.getInstance("SHA-256");
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException("JDK 에 SHA-256 이 없다", e);
        }
    }

    /** 읽히는 바이트를 여러 다이제스트에 흘린다. */
    private static final class HashingInputStream extends FilterInputStream {
        private final List<ChecksumAlgorithm.Hasher> hashers;

        HashingInputStream(InputStream in, List<ChecksumAlgorithm.Hasher> hashers) {
            super(in);
            this.hashers = hashers;
        }

        @Override
        public int read() throws IOException {
            int b = super.read();
            if (b >= 0) {
                byte[] one = {(byte) b};
                hashers.forEach(h -> h.update(one, 0, 1));
            }
            return b;
        }

        @Override
        public int read(byte[] buffer, int offset, int length) throws IOException {
            int n = super.read(buffer, offset, length);
            if (n > 0) {
                hashers.forEach(h -> h.update(buffer, offset, n));
            }
            return n;
        }
    }

    /** 실제로 읽힌 바이트 수와 본문 끝(EOF)을 본 적이 있는지 센다 — 실패가 누구 탓인지 가리려고. */
    private static final class CountingInputStream extends FilterInputStream {
        private long count;
        private boolean sawEnd;

        CountingInputStream(InputStream in) {
            super(in);
        }

        /** 본문이 expected 바이트에 못 미친 채 끝났다. */
        boolean endedEarly(long expected) {
            return sawEnd && count < expected;
        }

        @Override
        public int read() throws IOException {
            int b = super.read();
            if (b >= 0) {
                count++;
            } else {
                sawEnd = true;
            }
            return b;
        }

        @Override
        public int read(byte[] buffer, int offset, int length) throws IOException {
            int n = super.read(buffer, offset, length);
            if (n > 0) {
                count += n;
            } else if (n < 0) {
                sawEnd = true;
            }
            return n;
        }
    }
}
