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
import minidrive.objstore.domain.object.ETag;
import org.junit.jupiter.api.Test;

class BlobWriterTest {

    private final InMemoryBlobStore store = new InMemoryBlobStore();
    private final BlobWriter writer = new BlobWriter(store);
    private final byte[] data = "hello".getBytes();

    private BodyStream body(byte[] content, long length, Optional<String> md5, Optional<String> sha256) {
        return new BodyStream(new ByteArrayInputStream(content), length, md5, sha256);
    }

    @Test
    void 기대값이_맞으면_blob_을_남기고_MD5_ETag_를_준다() {
        String md5 = Base64.getEncoder().encodeToString(ETag.newMd5().digest(data));
        String sha256 = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824";
        BlobWriter.WrittenBlob blob = writer.write(body(data, 5, Optional.of(md5), Optional.of(sha256)));
        assertThat(blob.etag().value()).isEqualTo("5d41402abc4b2a76b9719d911017c592");
        assertThat(blob.segment().length()).isEqualTo(5);
        assertThat(store.size()).isEqualTo(1);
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
    void 상한을_넘으면_받기_전에_거절한다() {
        assertRejected(body(data, BlobWriter.MAX_BLOB_SIZE + 1, Optional.empty(), Optional.empty()), ErrorType.ENTITY_TOO_LARGE);
    }

    private void assertRejected(BodyStream body, ErrorType expected) {
        assertThatThrownBy(() -> writer.write(body))
                .isInstanceOfSatisfying(ObjstoreException.class, e -> assertThat(e.type()).isEqualTo(expected));
    }
}
