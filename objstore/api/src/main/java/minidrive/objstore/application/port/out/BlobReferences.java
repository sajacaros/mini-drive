package minidrive.objstore.application.port.out;

import java.util.Collection;
import java.util.Set;
import minidrive.objstore.domain.object.BlobId;

/** 메타데이터 쪽에서 blob 을 가리키는 것(객체·파트 세그먼트)이 있는지. */
public interface BlobReferences {

    /** ids 중 하나라도 세그먼트가 가리키는 것만 돌려준다. */
    Set<BlobId> findReferenced(Collection<BlobId> ids);
}
