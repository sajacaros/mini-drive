package minidrive.objstore.application.port.out;

import java.io.InputStream;
import minidrive.objstore.domain.object.BlobId;
import minidrive.objstore.domain.object.Segment;

/** 데이터 저장소(데이터 노드). 객체 이름을 모르고 blob 만 안다. */
public interface BlobStore {

    /** content 에서 정확히 length 바이트를 읽어 저장한다. */
    BlobId put(InputStream content, long length);

    /** 세그먼트 구간을 읽는다. 반환한 스트림은 호출자가 닫는다. */
    InputStream open(Segment segment);

    /** 없어도 성공이다. */
    void delete(BlobId id);

    boolean isAvailable();
}
