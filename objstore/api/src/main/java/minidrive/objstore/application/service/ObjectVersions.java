package minidrive.objstore.application.service;

import java.util.Optional;
import minidrive.objstore.application.port.out.ObjectRepository;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.object.DeleteMarker;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectVersion;
import minidrive.objstore.domain.object.StoredObject;
import minidrive.objstore.domain.object.VersionId;
import org.springframework.stereotype.Component;

/** 데이터가 있는 버전을 찾는다. 읽기·복사·파트 복사가 같은 규칙(없음·삭제 표시 구분)을 쓴다. */
@Component
class ObjectVersions {

    private final ObjectRepository objects;

    ObjectVersions(ObjectRepository objects) {
        this.objects = objects;
    }

    StoredObject requireData(ObjectLocator locator, Optional<VersionId> versionId) {
        ObjectVersion version = versionId
                .map(id -> objects.findVersion(locator, id).orElseThrow(() ->
                        new ObjstoreException(ErrorType.VERSION_NOT_FOUND, "버전이 없다: " + locator + "?versionId=" + id)))
                .orElseGet(() -> objects.findLatest(locator).orElseThrow(() ->
                        new ObjstoreException(ErrorType.OBJECT_NOT_FOUND, "객체가 없다: " + locator)));
        return switch (version) {
            case StoredObject object -> object;
            case DeleteMarker marker when versionId.isPresent() -> throw new ObjstoreException(
                    ErrorType.VERSION_IS_DELETE_MARKER, "삭제 표시에는 데이터가 없다: " + locator);
            case DeleteMarker marker -> throw new ObjstoreException(
                    ErrorType.OBJECT_DELETED, "객체가 지워졌다(최신 버전이 삭제 표시): " + locator);
        };
    }
}
