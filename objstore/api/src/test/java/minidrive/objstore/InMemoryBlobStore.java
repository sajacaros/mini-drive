package minidrive.objstore;

import java.io.ByteArrayInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.UncheckedIOException;
import java.time.Clock;
import java.time.Instant;
import java.util.Arrays;
import java.util.Comparator;
import java.util.List;
import java.util.Optional;
import java.util.OptionalLong;
import java.util.zip.CRC32C;
import java.util.Map;
import java.util.UUID;
import java.util.concurrent.ConcurrentHashMap;
import minidrive.objstore.application.port.out.BlobStore;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.object.BlobId;
import minidrive.objstore.domain.object.Segment;

/** 테스트용 데이터 저장소. 포트 뒤를 바꿔 끼울 수 있다는 것 자체가 헥사고날 구조의 확인이다. */
public class InMemoryBlobStore implements BlobStore {

    private final Map<BlobId, byte[]> blobs = new ConcurrentHashMap<>();
    private final Map<BlobId, Instant> createdAt = new ConcurrentHashMap<>();
    private Clock clock = Clock.systemUTC();

    public InMemoryBlobStore withClock(Clock clock) {
        this.clock = clock;
        return this;
    }

    @Override
    public PutResult put(InputStream content, long length) {
        try {
            byte[] data = content.readNBytes((int) length);
            if (data.length != length) {
                throw new ObjstoreException(ErrorType.STORAGE_UNAVAILABLE, "본문이 짧다");
            }
            BlobId id = new BlobId(BlobId.LEGACY_GROUP, UUID.randomUUID());
            blobs.put(id, data);
            createdAt.put(id, clock.instant());
            CRC32C crc = new CRC32C();
            crc.update(data);
            return new PutResult(id, OptionalLong.of(crc.getValue()));
        } catch (IOException e) {
            throw new UncheckedIOException(e);
        }
    }

    @Override
    public InputStream open(Segment segment) {
        byte[] data = blobs.get(segment.blobId());
        if (data == null) {
            throw new ObjstoreException(ErrorType.STORAGE_UNAVAILABLE, "blob 이 없다");
        }
        return new ByteArrayInputStream(Arrays.copyOfRange(data, (int) segment.offset(),
                (int) (segment.offset() + segment.length())));
    }

    @Override
    public void delete(BlobId id) {
        blobs.remove(id);
        createdAt.remove(id);
    }

    @Override
    public List<StoredBlob> list(Optional<BlobId> after, Instant createdBefore, int limit) {
        return blobs.keySet().stream()
                .filter(id -> after.isEmpty() || id.toString().compareTo(after.get().toString()) > 0)
                .filter(id -> createdAt.get(id).isBefore(createdBefore))
                .sorted(Comparator.comparing(BlobId::toString))
                .limit(limit)
                .map(id -> new StoredBlob(id, blobs.get(id).length, createdAt.get(id)))
                .toList();
    }

    public boolean contains(BlobId id) {
        return blobs.containsKey(id);
    }

    @Override
    public boolean isAvailable() {
        return true;
    }

    public int size() {
        return blobs.size();
    }
}
