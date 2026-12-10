package minidrive.objstore.application.service;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import java.io.ByteArrayInputStream;
import java.util.Base64;
import java.util.Optional;
import minidrive.objstore.InMemoryBlobStore;
import minidrive.objstore.application.port.in.BodyStream;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.object.ChecksumAlgorithm;
import minidrive.objstore.domain.object.ETag;
import minidrive.objstore.domain.object.ObjectChecksum;
import minidrive.objstore.domain.object.StripePolicy;
import org.junit.jupiter.api.Test;

class BlobWriterTest {

    private final InMemoryBlobStore store = new InMemoryBlobStore();
    private final BlobWriter writer = new BlobWriter(store, StripePolicy.defaults());
    private final byte[] data = "hello".getBytes();

    private BodyStream body(byte[] content, long length, Optional<String> md5, Optional<String> sha256) {
        return new BodyStream(new ByteArrayInputStream(content), length, md5, sha256);
    }

    @Test
    void 기대값이_맞으면_blob_을_남기고_MD5_ETag_를_준다() {
        String md5 = Base64.getEncoder().encodeToString(ETag.newMd5().digest(data));
        String sha256 = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824";
        BlobWriter.Written blob = writer.write(body(data, 5, Optional.of(md5), Optional.of(sha256)));
        assertThat(blob.etag().value()).isEqualTo("5d41402abc4b2a76b9719d911017c592");
        assertThat(blob.segments().items()).singleElement().satisfies(s -> assertThat(s.length()).isEqualTo(5));
        assertThat(store.size()).isEqualTo(1);
    }

    @Test
    void 서명이_본문을_덮지_않으면_SHA256_을_계산하지_않는다() throws Exception {
        java.util.concurrent.atomic.AtomicInteger made = new java.util.concurrent.atomic.AtomicInteger();
        BlobWriter counting = new BlobWriter(store, StripePolicy.defaults(), () -> {
            made.incrementAndGet();
            try {
                return java.security.MessageDigest.getInstance("SHA-256");
            } catch (java.security.NoSuchAlgorithmException e) {
                throw new IllegalStateException(e);
            }
        });
        counting.write(body(data, 5, Optional.empty(), Optional.empty())); // UNSIGNED-PAYLOAD·presigned
        assertThat(made).as("비교할 값이 없으면 계산하지 않는다").hasValue(0);
        counting.write(body(data, 5, Optional.empty(),
                Optional.of("2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824")));
        assertThat(made).hasValue(1);
        assertThatThrownBy(() -> counting.write(body(data, 5, Optional.empty(), Optional.of("00".repeat(32)))))
                .isInstanceOfSatisfying(ObjstoreException.class,
                        e -> assertThat(e.type()).isEqualTo(ErrorType.CONTENT_SHA256_MISMATCH));
    }

    private BodyStream withChecksum(ChecksumAlgorithm algorithm, String base64) {
        return new BodyStream(new ByteArrayInputStream(data), 5, Optional.empty(), Optional.empty(),
                Optional.of(new ObjectChecksum(algorithm, base64)));
    }

    private static String digest(ChecksumAlgorithm algorithm, byte[] content) {
        ChecksumAlgorithm.Hasher hasher = algorithm.newHasher();
        hasher.update(content, 0, content.length);
        return Base64.getEncoder().encodeToString(hasher.digest());
    }

    @Test
    void 추가_체크섬이_맞으면_받고_다르면_BadDigest_로_거절하고_blob_을_지운다() {
        for (ChecksumAlgorithm algorithm : ChecksumAlgorithm.values()) {
            writer.write(withChecksum(algorithm, digest(algorithm, data)));
        }
        assertThat(store.size()).isEqualTo(ChecksumAlgorithm.values().length);
        for (ChecksumAlgorithm algorithm : ChecksumAlgorithm.values()) {
            assertThatThrownBy(() -> writer.write(withChecksum(algorithm, digest(algorithm, "world".getBytes()))))
                    .isInstanceOfSatisfying(ObjstoreException.class, e -> {
                        assertThat(e.type()).isEqualTo(ErrorType.CHECKSUM_MISMATCH);
                        assertThat(e.getMessage()).isEqualTo("The " + algorithm.name()
                                + " you specified did not match the calculated checksum.");
                    });
        }
        assertThat(store.size()).as("거절한 blob 은 지운다").isEqualTo(ChecksumAlgorithm.values().length);
    }

    @Test
    void 데이터_노드가_받은_CRC32C_가_보낸_것과_다르면_전송_중_손상으로_보고_지운다() {
        InMemoryBlobStore tampering = new InMemoryBlobStore() {
            @Override
            public PutResult put(java.io.InputStream content, long length) {
                PutResult real = super.put(content, length);
                return new PutResult(real.id(), java.util.OptionalLong.of(real.crc32c().getAsLong() ^ 1));
            }
        };
        assertThatThrownBy(() -> new BlobWriter(tampering, StripePolicy.defaults()).write(body(data, 5, Optional.empty(), Optional.empty())))
                .isInstanceOfSatisfying(ObjstoreException.class,
                        e -> assertThat(e.type()).as("503 이어야 클라이언트가 다시 보낸다").isEqualTo(ErrorType.STORAGE_UNAVAILABLE));
        assertThat(tampering.size()).isZero();
    }

    @Test
    void 서명된_본문_해시가_다르면_방금_쓴_blob_을_지우고_거절한다() {
        assertRejected(body(data, 5, Optional.empty(), Optional.of("00".repeat(32))), ErrorType.CONTENT_SHA256_MISMATCH);
        assertThat(store.size()).isZero();
    }

    @Test
    void Content_MD5_가_다르면_거절한다() {
        assertRejected(body(data, 5, Optional.of("AAAAAAAAAAAAAAAAAAAAAA=="), Optional.empty()), ErrorType.CONTENT_MD5_MISMATCH);
        assertThat(store.size()).isZero();
    }

    @Test
    void 본문이_선언한_길이보다_짧으면_IncompleteBody() {
        assertRejected(body(data, 10, Optional.empty(), Optional.empty()), ErrorType.INCOMPLETE_BODY);
    }

    @Test
    void 저장소가_본문을_다_읽기_전에_실패하면_저장소_탓으로_남긴다() {
        BlobWriter failing = new BlobWriter(new InMemoryBlobStore() {
            @Override
            public PutResult put(java.io.InputStream content, long length) {
                throw new ObjstoreException(ErrorType.STORAGE_UNAVAILABLE, "노드에 연결할 수 없다");
            }
        }, StripePolicy.defaults());
        assertThatThrownBy(() -> failing.write(body(data, 5, Optional.empty(), Optional.empty())))
                .isInstanceOfSatisfying(ObjstoreException.class,
                        e -> assertThat(e.type()).as("503 이어야 클라이언트가 다시 시도한다")
                                .isEqualTo(ErrorType.STORAGE_UNAVAILABLE));
    }

    @Test
    void 상한을_넘으면_받기_전에_거절한다() {
        assertRejected(body(data, BlobWriter.MAX_BODY_SIZE + 1, Optional.empty(), Optional.empty()), ErrorType.ENTITY_TOO_LARGE);
    }

    private void assertRejected(BodyStream body, ErrorType expected) {
        assertThatThrownBy(() -> writer.write(body))
                .isInstanceOfSatisfying(ObjstoreException.class, e -> assertThat(e.type()).isEqualTo(expected));
    }
}
