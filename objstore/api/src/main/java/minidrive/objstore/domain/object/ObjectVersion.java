package minidrive.objstore.domain.object;

import java.time.Instant;

/** 한 키의 버전 하나. 데이터가 있는 버전({@link StoredObject}) 이거나 삭제 표시({@link DeleteMarker}) 다. */
public sealed interface ObjectVersion permits StoredObject, DeleteMarker {

    ObjectLocator locator();

    VersionId versionId();

    Instant lastModified();
}
