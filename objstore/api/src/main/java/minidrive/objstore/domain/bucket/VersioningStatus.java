package minidrive.objstore.domain.bucket;

import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;

/** 버킷의 버전 관리 상태. 꺼짐 → 켜짐 ↔ 일시 중지. 한 번 켜면 꺼짐으로 돌아갈 수 없다. */
public enum VersioningStatus {
    UNVERSIONED,
    ENABLED,
    SUSPENDED;

    /** 이 상태에서 next 로 바꿀 수 있는지 확인한다. */
    public VersioningStatus changeTo(VersioningStatus next) {
        if (next == UNVERSIONED) {
            throw new ObjstoreException(ErrorType.INVALID_ARGUMENT, "버전 관리는 Enabled 또는 Suspended 로만 바꿀 수 있다");
        }
        return next;
    }
}
