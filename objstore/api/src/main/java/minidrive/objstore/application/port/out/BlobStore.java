package minidrive.objstore.application.port.out;

import java.io.InputStream;
import java.time.Instant;
import java.util.List;
import java.util.Optional;
import java.util.OptionalLong;
import minidrive.objstore.domain.object.BlobId;
import minidrive.objstore.domain.object.Segment;

/** 데이터 저장소(데이터 노드). 객체 이름을 모르고 blob 만 안다. */
public interface BlobStore {

    /**
     * content 에서 정확히 length 바이트를 읽어 저장한다. 저장소가 받은 바이트의 CRC32C 를 알려 주면 함께 돌려준다 —
     * 쓰는 쪽이 자기가 보낸 바이트의 CRC32C 와 대조해 전송 중 손상을 잡는다(spec 2.3절).
     */
    PutResult put(InputStream content, long length);

    /** @param crc32c 저장소가 받은 바이트의 CRC32C(데이터 노드가 디스크에 쓴 값). 모르면 비어 있다. */
    record PutResult(BlobId id, OptionalLong crc32c) {
    }

    /** 세그먼트 구간을 읽는다. 반환한 스트림은 호출자가 닫는다. */
    InputStream open(Segment segment);

    /** 없어도 성공이다. */
    void delete(BlobId id);

    boolean isAvailable();

    /**
     * 삭제되지 않았고 createdBefore 전에 만들어진 blob 을 id 순으로 after 다음부터 limit 개.
     * 쓰레기 수집이 메타데이터와 대조할 때 쓴다.
     */
    List<StoredBlob> list(Optional<BlobId> after, Instant createdBefore, int limit);

    record StoredBlob(BlobId id, long size, Instant createdAt) {
    }
}
