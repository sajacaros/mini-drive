package minidrive.objstore.application.service;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import java.io.ByteArrayInputStream;
import java.io.ByteArrayOutputStream;
import java.io.InputStream;
import java.security.MessageDigest;
import java.util.Base64;
import java.util.HexFormat;
import java.util.List;
import java.util.Optional;
import java.util.OptionalLong;
import java.util.Random;
import java.util.concurrent.atomic.AtomicInteger;
import minidrive.objstore.InMemoryBlobStore;
import minidrive.objstore.application.port.in.BodyStream;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.object.ChecksumAlgorithm;
import minidrive.objstore.domain.object.ObjectChecksum;
import minidrive.objstore.domain.object.Segment;
import minidrive.objstore.domain.object.StripePolicy;
import org.junit.jupiter.api.Test;

/** 본문을 스트라이프(기본 8 MiB)로 잘라 blob 여러 개로 쓰는 일(spec 4.4절). */
class BlobWriterStripeTest {

    private static final int MIB = 1 << 20;
    private static final int STRIPE = 8 * MIB;

    private final InMemoryBlobStore store = new InMemoryBlobStore();
    private final BlobWriter writer = new BlobWriter(store, StripePolicy.defaults());

    private static byte[] random(int size) {
        byte[] data = new byte[size];
        new Random(size).nextBytes(data);
        return data;
    }

    private static BodyStream body(byte[] data) {
        return new BodyStream(new ByteArrayInputStream(data), data.length, Optional.empty(), Optional.empty());
    }

    private static String md5Hex(byte[] data) throws Exception {
        return HexFormat.of().formatHex(MessageDigest.getInstance("MD5").digest(data));
    }

    private byte[] readBack(BlobWriter.Written written) throws Exception {
        ByteArrayOutputStream out = new ByteArrayOutputStream();
        try (InputStream in = new SegmentedInputStream(written.segments(), store::open)) {
            in.transferTo(out);
        }
        return out.toByteArray();
    }

    private static List<Long> lengths(BlobWriter.Written written) {
        return written.segments().items().stream().map(Segment::length).toList();
    }

    @Test
    void 경계_크기마다_blob_수와_길이() throws Exception {
        record Case(int size, List<Long> expected) {
        }
        List<Case> cases = List.of(
                new Case(0, List.of(0L)),                          // 빈 본문도 blob 하나(지금까지와 같다)
                new Case(1, List.of(1L)),
                new Case(STRIPE - 1, List.of((long) STRIPE - 1)),
                new Case(STRIPE, List.of((long) STRIPE)),          // 딱 8 MiB 는 하나
                new Case(STRIPE + 1, List.of((long) STRIPE, 1L)),  // 1 바이트 넘치면 둘
                new Case(10 * MIB, List.of((long) STRIPE, 2L * MIB)),  // 10 MiB 파트 → 8 + 2
                new Case(3 * STRIPE + 7, List.of((long) STRIPE, (long) STRIPE, (long) STRIPE, 7L)));
        for (Case c : cases) {
            byte[] data = random(c.size());
            int before = store.size();
            BlobWriter.Written written = writer.write(body(data));
            assertThat(lengths(written)).as("%d 바이트", c.size()).isEqualTo(c.expected());
            assertThat(written.segments().items()).allSatisfy(s -> assertThat(s.offset()).isZero());
            assertThat(written.segments().items().stream().map(Segment::blobId).distinct()).hasSize(c.expected().size());
            assertThat(store.size() - before).isEqualTo(c.expected().size());
            assertThat(written.etag().value()).as("ETag 는 본문 전체의 MD5 그대로").isEqualTo(md5Hex(data));
            assertThat(readBack(written)).isEqualTo(data);
        }
    }

    @Test
    void 기대값은_스트라이프를_넘어_본문_전체로_대조한다() {
        byte[] data = random(2 * STRIPE + 123);
        String md5 = Base64.getEncoder().encodeToString(md5(data));
        String sha256 = sha256Hex(data);
        writer.write(new BodyStream(new ByteArrayInputStream(data), data.length, Optional.of(md5), Optional.of(sha256)));
        assertThat(store.size()).isEqualTo(3);
    }

    @Test
    void 추가_체크섬은_본문_전체의_값이고_스트라이프_CRC32C_와_섞이지_않는다() {
        byte[] data = random(STRIPE + 5 * MIB);
        for (ChecksumAlgorithm algorithm : ChecksumAlgorithm.values()) {
            writer.write(withChecksum(data, algorithm, digest(algorithm, data)));
        }
        assertThat(store.size()).isEqualTo(2 * ChecksumAlgorithm.values().length);

        // 첫 스트라이프만의 crc32c 를 보내면 본문 전체와 다르므로 거절해야 한다
        byte[] firstStripe = java.util.Arrays.copyOf(data, STRIPE);
        for (ChecksumAlgorithm algorithm : ChecksumAlgorithm.values()) {
            assertThatThrownBy(() -> writer.write(withChecksum(data, algorithm, digest(algorithm, firstStripe))))
                    .isInstanceOfSatisfying(ObjstoreException.class,
                            e -> assertThat(e.type()).isEqualTo(ErrorType.CHECKSUM_MISMATCH));
        }
        assertThat(store.size()).as("거절한 본문의 스트라이프는 모두 지운다").isEqualTo(2 * ChecksumAlgorithm.values().length);
    }

    @Test
    void 끝에서_서명_해시가_다르면_이미_쓴_스트라이프를_모두_지운다() {
        byte[] data = random(3 * STRIPE);
        assertThatThrownBy(() -> writer.write(
                new BodyStream(new ByteArrayInputStream(data), data.length, Optional.empty(), Optional.of("00".repeat(32)))))
                .isInstanceOfSatisfying(ObjstoreException.class,
                        e -> assertThat(e.type()).isEqualTo(ErrorType.CONTENT_SHA256_MISMATCH));
        assertThat(store.size()).isZero();
    }

    @Test
    void 중간_스트라이프에서_저장소가_실패하면_앞서_쓴_스트라이프를_지우고_503() {
        AtomicInteger puts = new AtomicInteger();
        InMemoryBlobStore failingThird = new InMemoryBlobStore() {
            @Override
            public PutResult put(InputStream content, long length) {
                if (puts.incrementAndGet() == 3) {
                    throw new ObjstoreException(ErrorType.STORAGE_UNAVAILABLE, "노드에 연결할 수 없다");
                }
                return super.put(content, length);
            }
        };
        byte[] data = random(4 * STRIPE);
        assertThatThrownBy(() -> new BlobWriter(failingThird, StripePolicy.defaults()).write(body(data)))
                .isInstanceOfSatisfying(ObjstoreException.class,
                        e -> assertThat(e.type()).isEqualTo(ErrorType.STORAGE_UNAVAILABLE));
        assertThat(puts).as("실패한 뒤로는 더 쓰지 않는다").hasValue(3);
        assertThat(failingThird.size()).isZero();
    }

    @Test
    void 클라이언트_본문이_중간에_끝나면_IncompleteBody_이고_앞서_쓴_스트라이프를_지운다() {
        byte[] data = random(2 * STRIPE + MIB); // 선언은 3 스트라이프어치, 실제는 2와 조금
        BodyStream shortBody = new BodyStream(new ByteArrayInputStream(data), 3L * STRIPE, Optional.empty(), Optional.empty());
        assertThatThrownBy(() -> writer.write(shortBody))
                .isInstanceOfSatisfying(ObjstoreException.class,
                        e -> assertThat(e.type()).isEqualTo(ErrorType.INCOMPLETE_BODY));
        assertThat(store.size()).isZero();
    }

    @Test
    void 데이터_노드_CRC32C_는_스트라이프마다_대조한다() {
        AtomicInteger puts = new AtomicInteger();
        InMemoryBlobStore tamperingSecond = new InMemoryBlobStore() {
            @Override
            public PutResult put(InputStream content, long length) {
                PutResult real = super.put(content, length);
                if (puts.incrementAndGet() == 2) {
                    return new PutResult(real.id(), OptionalLong.of(real.crc32c().getAsLong() ^ 1));
                }
                return real;
            }
        };
        byte[] data = random(3 * STRIPE);
        assertThatThrownBy(() -> new BlobWriter(tamperingSecond, StripePolicy.defaults()).write(body(data)))
                .isInstanceOfSatisfying(ObjstoreException.class,
                        e -> assertThat(e.type()).isEqualTo(ErrorType.STORAGE_UNAVAILABLE));
        assertThat(puts).hasValue(2);
        assertThat(tamperingSecond.size()).as("손상된 스트라이프와 그 앞의 것까지 지운다").isZero();
    }

    @Test
    void 지우기가_실패해도_원래_오류를_돌려준다() {
        InMemoryBlobStore undeletable = new InMemoryBlobStore() {
            @Override
            public void delete(minidrive.objstore.domain.object.BlobId id) {
                throw new ObjstoreException(ErrorType.STORAGE_UNAVAILABLE, "삭제 실패");
            }
        };
        byte[] data = random(STRIPE + 1);
        assertThatThrownBy(() -> new BlobWriter(undeletable, StripePolicy.defaults()).write(
                new BodyStream(new ByteArrayInputStream(data), data.length, Optional.of("AAAAAAAAAAAAAAAAAAAAAA=="), Optional.empty())))
                .isInstanceOfSatisfying(ObjstoreException.class,
                        e -> assertThat(e.type()).isEqualTo(ErrorType.CONTENT_MD5_MISMATCH));
    }

    @Test
    void 스트라이프_크기는_설정을_따른다() {
        BlobWriter small = new BlobWriter(store, new StripePolicy(StripePolicy.MIN_SIZE));
        BlobWriter.Written written = small.write(body(random(5 * MIB + 1)));
        assertThat(written.segments().items()).hasSize(6);
    }

    private static BodyStream withChecksum(byte[] data, ChecksumAlgorithm algorithm, String base64) {
        return new BodyStream(new ByteArrayInputStream(data), data.length, Optional.empty(), Optional.empty(),
                Optional.of(new ObjectChecksum(algorithm, base64)));
    }

    private static String digest(ChecksumAlgorithm algorithm, byte[] content) {
        ChecksumAlgorithm.Hasher hasher = algorithm.newHasher();
        hasher.update(content, 0, content.length);
        return Base64.getEncoder().encodeToString(hasher.digest());
    }

    private static byte[] md5(byte[] data) {
        return minidrive.objstore.domain.object.ETag.newMd5().digest(data);
    }

    private static String sha256Hex(byte[] data) {
        try {
            return HexFormat.of().formatHex(MessageDigest.getInstance("SHA-256").digest(data));
        } catch (Exception e) {
            throw new IllegalStateException(e);
        }
    }
}
