package minidrive.objstore.gc;

import static org.assertj.core.api.Assertions.assertThat;

import java.io.ByteArrayInputStream;
import java.sql.Connection;
import java.sql.Statement;
import java.util.Optional;
import javax.sql.DataSource;
import minidrive.objstore.InMemoryBlobStore;
import minidrive.objstore.TestcontainersConfiguration;
import minidrive.objstore.application.port.in.BodyStream;
import minidrive.objstore.application.port.in.GarbageCollectionUseCase;
import minidrive.objstore.application.port.in.MultipartUseCase;
import minidrive.objstore.application.port.in.ObjectUseCase;
import minidrive.objstore.application.port.in.UploadExpiryUseCase;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.application.port.out.BlobStore;
import minidrive.objstore.domain.multipart.PartNumber;
import minidrive.objstore.domain.multipart.UploadId;
import minidrive.objstore.domain.object.BlobId;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectMetadata;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.boot.test.context.TestConfiguration;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Import;
import org.springframework.context.annotation.Primary;

/**
 * 실제 PG(세그먼트·후보 표·advisory lock)와 메모리 데이터 저장소로 쓰레기 수집을 끝까지 돌린다.
 * 유예 시간 0 — 첫 실행이 후보로 적고, 다음 실행이 지운다.
 */
@SpringBootTest(properties = {
        "objstore.credentials.access-key=test-access",
        "objstore.credentials.secret-key=test-secret",
        "objstore.bootstrap-bucket=gc-bucket",
        "objstore.gc.enabled=false",
        "objstore.gc.grace=0s",
        "objstore.multipart.expire-after=0s",
})
@Import({TestcontainersConfiguration.class, GarbageCollectionIntegrationTest.BlobStoreConfig.class})
class GarbageCollectionIntegrationTest {

    @TestConfiguration
    static class BlobStoreConfig {
        @Bean
        @Primary
        InMemoryBlobStore inMemoryBlobStore() {
            return new InMemoryBlobStore();
        }
    }

    @Autowired
    ObjectUseCase objects;
    @Autowired
    MultipartUseCase multipart;
    @Autowired
    GarbageCollectionUseCase gc;
    @Autowired
    UploadExpiryUseCase uploadExpiry;
    @Autowired
    InMemoryBlobStore blobs;
    @Autowired
    DataSource dataSource;

    private static ObjectLocator at(String key) {
        return ObjectLocator.of("gc-bucket", key);
    }

    private static BodyStream body(int size) {
        return new BodyStream(new ByteArrayInputStream(new byte[size]), size, Optional.empty(), Optional.empty());
    }

    private BlobId put(String key) {
        return objects.put(at(key), new ObjectMetadata(null, null), body(10)).segments().items().getFirst().blobId();
    }

    /** 후보로 적는 실행 + 지우는 실행. 시각이 바뀌어야 "처음 본 시각 < 지금" 이 성립한다. */
    private void collectTwice() throws InterruptedException {
        Thread.sleep(5);
        gc.collect();
        Thread.sleep(5);
        gc.collect();
    }

    @Test
    void 덮어쓰거나_지운_객체의_blob_을_회수한다() throws Exception {
        BlobId first = put("overwrite");
        BlobId second = put("overwrite");
        BlobId removed = put("removed");
        objects.delete(at("removed"), Optional.empty());

        collectTwice();

        assertThat(blobs.contains(first)).as("덮어써진 옛 내용").isFalse();
        assertThat(blobs.contains(removed)).as("지운 객체").isFalse();
        assertThat(blobs.contains(second)).as("현재 내용").isTrue();
    }

    @Test
    void 복사본이_가리키는_blob_은_원본을_지워도_남는다() throws Exception {
        BlobId shared = put("copy/src");
        objects.copy(at("copy/src"), Optional.empty(), at("copy/dst"), Optional.empty());
        objects.delete(at("copy/src"), Optional.empty());

        collectTwice();

        assertThat(blobs.contains(shared)).isTrue();
        assertThat(objects.head(at("copy/dst"), Optional.empty()).size()).isEqualTo(10);
    }

    @Test
    void 진행_중인_멀티파트의_파트는_남기고_중단하면_회수한다() throws Exception {
        UploadId upload = multipart.initiate(at("mp"), new ObjectMetadata(null, null)).id();
        BlobId part = multipart.uploadPart(at("mp"), upload, new PartNumber(1), body(10))
                .segments().items().getFirst().blobId();

        collectTwice();
        assertThat(blobs.contains(part)).as("진행 중").isTrue();

        multipart.abort(at("mp"), upload);
        collectTwice();
        assertThat(blobs.contains(part)).as("중단 후").isFalse();
    }

    @Test
    void 만료된_멀티파트는_중단되고_파트는_다음_수집에서_회수된다() throws Exception {
        UploadId upload = multipart.initiate(at("expire/mp"), new ObjectMetadata(null, null)).id();
        BlobId part = multipart.uploadPart(at("expire/mp"), upload, new PartNumber(1), body(10))
                .segments().items().getFirst().blobId();
        BlobId kept = put("expire/finished");

        Thread.sleep(5);
        assertThat(uploadExpiry.abortExpiredUploads()).isGreaterThanOrEqualTo(1);
        org.assertj.core.api.Assertions.assertThatThrownBy(() -> multipart.listParts(at("expire/mp"), upload, 0, 10))
                .isInstanceOf(ObjstoreException.class);

        collectTwice();
        assertThat(blobs.contains(part)).as("만료된 업로드의 파트").isFalse();
        assertThat(blobs.contains(kept)).as("완료된 객체").isTrue();
    }

    private static java.util.List<BlobId> blobIds(minidrive.objstore.domain.object.Segments segments) {
        return segments.items().stream().map(minidrive.objstore.domain.object.Segment::blobId).toList();
    }

    /** 3-10: 스트라이프로 blob 이 여럿인 파트·객체도 모두 회수한다. */
    @Test
    void 다시_올린_파트와_지운_객체의_스트라이프_blob_을_모두_회수한다() throws Exception {
        int stripedSize = 17 << 20; // 8 + 8 + 1 MiB
        UploadId upload = multipart.initiate(at("stripe/mp"), new ObjectMetadata(null, null)).id();
        java.util.List<BlobId> oldPart = blobIds(multipart.uploadPart(at("stripe/mp"), upload, new PartNumber(1),
                body(stripedSize)).segments());
        java.util.List<BlobId> newPart = blobIds(multipart.uploadPart(at("stripe/mp"), upload, new PartNumber(1),
                body(stripedSize)).segments());
        java.util.List<BlobId> object = blobIds(objects.put(at("stripe/obj"), new ObjectMetadata(null, null),
                body(stripedSize)).segments());
        assertThat(oldPart).hasSize(3);
        assertThat(object).hasSize(3);
        objects.delete(at("stripe/obj"), Optional.empty());

        collectTwice();

        assertThat(oldPart).as("같은 번호로 다시 올려 버려진 파트의 스트라이프").noneMatch(blobs::contains);
        assertThat(object).as("지운 객체의 스트라이프").noneMatch(blobs::contains);
        assertThat(newPart).as("진행 중 업로드의 현재 파트").allMatch(blobs::contains);
    }

    @Test
    void 다른_인스턴스가_잠금을_쥐고_있으면_건너뛴다() throws Exception {
        try (Connection other = dataSource.getConnection(); Statement statement = other.createStatement()) {
            statement.execute("select pg_advisory_lock(hashtext('objstore-gc'))");
            assertThat(gc.collect().skipped()).isTrue();
            statement.execute("select pg_advisory_unlock(hashtext('objstore-gc'))");
        }
        assertThat(gc.collect().skipped()).isFalse();
    }
}
