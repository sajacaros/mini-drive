package minidrive.objstore.application.service;

import java.io.FilterInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.security.DigestInputStream;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.Base64;
import java.util.HexFormat;
import java.util.Optional;
import java.util.function.Supplier;
import minidrive.objstore.application.port.in.BodyStream;
import minidrive.objstore.application.port.out.BlobStore;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.object.BlobId;
import minidrive.objstore.domain.object.ETag;
import minidrive.objstore.domain.object.Segment;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.stereotype.Component;

/**
 * 클라이언트 본문을 데이터 노드로 흘려보내며 MD5(ETag)를 계산하고, 서명이 본문 해시를 덮을 때만 SHA256 을 계산한다
 * (UNSIGNED-PAYLOAD·presigned 는 비교할 값이 없다 — 8 MiB 파트마다 SHA256 을 헛되이 계산하던 것, spec 2.3절).
 * 기대값과 다르면 방금 쓴 blob 을 지우고 거절한다 — 메타데이터를 쓰기 전이므로 아무도 그 blob 을 모른다.
 */
@Component
class BlobWriter {

    /** blob 하나의 상한. S3 의 PutObject·UploadPart 상한과 같다. */
    static final long MAX_BLOB_SIZE = 5L * 1024 * 1024 * 1024;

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
        InputStream digested = new DigestInputStream(body.content(), md5);
        if (sha256.isPresent()) {
            digested = new DigestInputStream(digested, sha256.get());
        }
        CountingInputStream counted = new CountingInputStream(digested);

        BlobId blobId;
        try {
            blobId = blobStore.put(counted, body.length());
        } catch (ObjstoreException e) {
            // 클라이언트 본문이 정말 일찍 끝났을 때만 클라이언트 탓(400)이다. 저장소가 다 읽기 전에 실패했으면
            // 저장소 탓(503) 그대로 둔다 — 그래야 S3 클라이언트가 다시 시도한다.
            if (counted.endedEarly(body.length())) {
                throw new ObjstoreException(ErrorType.INCOMPLETE_BODY,
                        "본문이 Content-Length(%d)보다 짧다".formatted(body.length()), e);
            }
            throw e;
        }

        byte[] md5Digest = md5.digest();
        if (body.expectedMd5Base64().filter(expected -> !expected.equals(Base64.getEncoder().encodeToString(md5Digest))).isPresent()) {
            blobStore.delete(blobId);
            throw new ObjstoreException(ErrorType.CONTENT_MD5_MISMATCH, "Content-MD5 가 본문과 다르다");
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
