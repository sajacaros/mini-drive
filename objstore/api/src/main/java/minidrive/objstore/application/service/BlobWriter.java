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
import minidrive.objstore.domain.object.Segments;
import minidrive.objstore.domain.object.StripePolicy;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.stereotype.Component;

/**
 * 클라이언트 본문을 스트라이프(기본 8 MiB, spec 4.4절)로 잘라 blob 여러 개로 데이터 노드에 흘려보내며 검증용 값을
 * 계산한다(spec 2.3절). 결과는 스트라이프마다 통 blob 세그먼트 하나씩인 목록이다 — 10 MiB 파트는 8 + 2 MiB blob 둘.
 *
 * <ul>
 *   <li>MD5 — ETag(S3 호환). Content-MD5 가 오면 대조. <b>본문 전체</b>에 대해</li>
 *   <li>SHA256 — 서명이 본문 해시를 덮을 때만(UNSIGNED-PAYLOAD·presigned 는 비교할 값이 없다). 본문 전체</li>
 *   <li>S3 추가 체크섬(x-amz-checksum-crc32·crc32c·crc64nvme·sha1·sha256) — 오면 그 알고리즘으로 본문 전체를 계산해
 *       대조(BadDigest)</li>
 *   <li>CRC32C — 늘, <b>blob(스트라이프)마다</b>. 데이터 노드가 받은 바이트의 CRC32C(디스크에 쓴 needle 의 값)와 대조해
 *       API → 노드 전송 중 손상을 잡는다(교재 "프로세스 경계마다 체크섬"). 본문 전체의 crc32c(추가 체크섬)와는 다른 값이라
 *       따로 계산한다</li>
 * </ul>
 * 어디서 실패하든(클라이언트 끊김·데이터 노드 오류·스트라이프 CRC 불일치·끝에서 본문 전체 값 불일치) 이 요청이 이미 쓴
 * blob 을 모두 지우고(최선 노력, 남은 것은 쓰레기 수집이 치운다) 거절한다 — 메타데이터를 쓰기 전이므로 아무도 그 blob 을 모른다.
 */
@Component
class BlobWriter {

    /** 한 번에 받는 본문(단일 PUT·파트 하나)의 상한. S3 의 PutObject·UploadPart 상한과 같다. blob 은 스트라이프 크기 이하다. */
    static final long MAX_BODY_SIZE = 5L * 1024 * 1024 * 1024;

    private static final Logger log = LoggerFactory.getLogger(BlobWriter.class);

    private final BlobStore blobStore;
    private final StripePolicy stripes;
    private final Supplier<MessageDigest> sha256Factory;

    @Autowired
    BlobWriter(BlobStore blobStore, StripePolicy stripes) {
        this(blobStore, stripes, BlobWriter::newSha256);
    }

    /** 테스트용: SHA256 을 언제 계산하는지 센다. */
    BlobWriter(BlobStore blobStore, StripePolicy stripes, Supplier<MessageDigest> sha256Factory) {
        this.blobStore = blobStore;
        this.stripes = stripes;
        this.sha256Factory = sha256Factory;
    }

    /** 쓴 본문. segments 는 스트라이프 순서대로 통 blob 하나씩이다. */
    record Written(Segments segments, ETag etag) {
    }

    Written write(BodyStream body) {
        if (body.length() > MAX_BODY_SIZE) {
            throw new ObjstoreException(ErrorType.ENTITY_TOO_LARGE, "한 번에 올릴 수 있는 크기(5 GiB)를 넘는다");
        }
        // 본문 전체에 대한 값들: MD5(ETag), SHA256(서명), 요청한 추가 체크섬
        MessageDigest md5 = ETag.newMd5();
        Optional<MessageDigest> sha256 = body.expectedSha256Hex().map(expected -> sha256Factory.get());
        Optional<ChecksumAlgorithm.Hasher> requested = body.expectedChecksum().map(c -> c.algorithm().newHasher());
        InputStream digested = new DigestInputStream(body.content(), md5);
        if (sha256.isPresent()) {
            digested = new DigestInputStream(digested, sha256.get());
        }
        if (requested.isPresent()) {
            digested = new HashingInputStream(digested, requested.get());
        }
        CountingInputStream counted = new CountingInputStream(digested);

        List<BlobId> written = new ArrayList<>();
        try {
            List<Segment> segments = new ArrayList<>();
            long remaining = body.length();
            do {
                long length = Math.min(stripes.size(), remaining);
                BlobId id = writeStripe(counted, length, body.length(), written);
                segments.add(Segment.wholeBlob(id, length));
                remaining -= length;
            } while (remaining > 0);

            byte[] md5Digest = md5.digest();
            verifyWholeBody(body, md5Digest, requested, sha256);
            return new Written(new Segments(segments), ETag.fromMd5(md5Digest));
        } catch (RuntimeException e) {
            deleteQuietly(written);
            throw e;
        }
    }

    /**
     * 본문에서 length 바이트를 blob 하나로 쓴다. 쓴 blob 은 written 에 바로 더한다(뒤에서 실패하면 지우려고).
     * 데이터 노드가 받은 바이트의 CRC32C 가 이 스트라이프에서 보낸 바이트의 CRC32C 와 다르면 전송 중 손상이다.
     */
    private BlobId writeStripe(CountingInputStream body, long length, long bodyLength, List<BlobId> written) {
        ChecksumAlgorithm.Hasher crc32c = ChecksumAlgorithm.CRC32C.newHasher();
        InputStream stripe = new HashingInputStream(new BoundedInputStream(body, length), crc32c);
        BlobStore.PutResult stored;
        try {
            stored = blobStore.put(stripe, length);
        } catch (ObjstoreException e) {
            // 클라이언트 본문이 정말 일찍 끝났을 때만 클라이언트 탓(400)이다. 저장소가 다 읽기 전에 실패했으면
            // 저장소 탓(503) 그대로 둔다 — 그래야 S3 클라이언트가 다시 시도한다.
            if (body.endedEarly(bodyLength)) {
                throw new ObjstoreException(ErrorType.INCOMPLETE_BODY,
                        "본문이 Content-Length(%d)보다 짧다".formatted(bodyLength), e);
            }
            throw e;
        }
        written.add(stored.id());
        long sent = Integer.toUnsignedLong(ByteBuffer.wrap(crc32c.digest()).getInt());
        if (stored.crc32c().isPresent() && stored.crc32c().getAsLong() != sent) {
            log.error("데이터 노드가 받은 바이트의 CRC32C({})가 보낸 바이트의 CRC32C({})와 다르다 — 전송 중 손상, blob {}",
                    stored.crc32c().getAsLong(), sent, stored.id());
            throw new ObjstoreException(ErrorType.STORAGE_UNAVAILABLE, "데이터 노드로 보내는 중 본문이 손상됐다");
        }
        return stored.id();
    }

    private static void verifyWholeBody(BodyStream body, byte[] md5Digest, Optional<ChecksumAlgorithm.Hasher> requested,
                                        Optional<MessageDigest> sha256) {
        if (body.expectedMd5Base64().filter(expected -> !expected.equals(Base64.getEncoder().encodeToString(md5Digest))).isPresent()) {
            throw new ObjstoreException(ErrorType.CONTENT_MD5_MISMATCH, "Content-MD5 가 본문과 다르다");
        }
        if (body.expectedChecksum().isPresent()) {
            ObjectChecksum expected = body.expectedChecksum().get();
            if (!expected.matches(requested.orElseThrow().digest())) {
                // S3 와 같은 문구(BadDigest)
                throw new ObjstoreException(ErrorType.CHECKSUM_MISMATCH,
                        "The %s you specified did not match the calculated checksum.".formatted(expected.algorithm().name()));
            }
        }
        if (sha256.isPresent()
                && !body.expectedSha256Hex().orElseThrow().equalsIgnoreCase(HexFormat.of().formatHex(sha256.get().digest()))) {
            throw new ObjstoreException(ErrorType.CONTENT_SHA256_MISMATCH, "x-amz-content-sha256 이 본문과 다르다");
        }
    }

    /** 실패한 요청이 이미 쓴 blob 을 지운다. 지우다 실패해도 원래 오류를 가리지 않는다 — 남은 것은 쓰레기 수집이 치운다. */
    private void deleteQuietly(List<BlobId> written) {
        for (BlobId id : written) {
            try {
                blobStore.delete(id);
            } catch (RuntimeException e) {
                log.warn("실패한 업로드의 blob {} 을 지우지 못했다 — 쓰레기 수집이 치운다: {}", id, e.getMessage());
            }
        }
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

        HashingInputStream(InputStream in, ChecksumAlgorithm.Hasher... hashers) {
            super(in);
            this.hashers = List.of(hashers);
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

    /**
     * 아래 스트림에서 최대 limit 바이트만 읽고 끝(EOF)을 알린다 — 스트라이프 하나 분량. 데이터 노드 클라이언트는 끝까지
     * 읽어 보내므로(transferTo) 경계를 여기서 긋는다. close 는 아래 스트림(클라이언트 본문)을 닫지 않는다.
     */
    private static final class BoundedInputStream extends InputStream {
        private final InputStream in;
        private long left;

        BoundedInputStream(InputStream in, long limit) {
            this.in = in;
            this.left = limit;
        }

        @Override
        public int read() throws IOException {
            if (left <= 0) {
                return -1;
            }
            int b = in.read();
            if (b >= 0) {
                left--;
            }
            return b;
        }

        @Override
        public int read(byte[] buffer, int offset, int length) throws IOException {
            if (length == 0) {
                return 0;
            }
            if (left <= 0) {
                return -1;
            }
            int n = in.read(buffer, offset, (int) Math.min(length, left));
            if (n > 0) {
                left -= n;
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
