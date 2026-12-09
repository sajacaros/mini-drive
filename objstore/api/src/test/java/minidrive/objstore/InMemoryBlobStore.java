package minidrive.objstore;

import java.io.ByteArrayInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.UncheckedIOException;
import java.util.Arrays;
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

    @Override
    public BlobId put(InputStream content, long length) {
        try {
            byte[] data = content.readNBytes((int) length);
            if (data.length != length) {
                throw new ObjstoreException(ErrorType.STORAGE_UNAVAILABLE, "본문이 짧다");
            }
            BlobId id = new BlobId(UUID.randomUUID());
            blobs.put(id, data);
            return id;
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
    }

    @Override
    public boolean isAvailable() {
        return true;
    }

    public int size() {
        return blobs.size();
    }
}
