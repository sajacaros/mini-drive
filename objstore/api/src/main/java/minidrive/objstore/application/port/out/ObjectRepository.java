package minidrive.objstore.application.port.out;

import java.util.List;
import java.util.Optional;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectSummary;
import minidrive.objstore.domain.object.StoredObject;

public interface ObjectRepository {

    Optional<StoredObject> find(ObjectLocator locator);

    /** 같은 키가 있으면 통째로 바꾼다. 같은 키에 동시에 저장하면 나중에 커밋한 쪽이 남는다. 버킷이 없으면 BUCKET_NOT_FOUND. */
    void save(StoredObject object);

    void delete(ObjectLocator locator);

    /** prefix 로 시작하고 afterKey 보다 큰 키를 바이트 순서로 limit 개까지. */
    List<ObjectSummary> findSummaries(BucketName bucket, String prefix, String afterKey, int limit);
}
