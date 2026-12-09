package minidrive.objstore.domain.object;

import java.time.Instant;
import java.util.Optional;
import minidrive.objstore.domain.bucket.VersioningStatus;

/** 버킷 버전 상태에 따라 쓰기·삭제가 무엇을 만드는지(spec/objstore-design.md 9.6절 표). */
public final class VersioningRules {

    private VersioningRules() {
    }

    /** PUT·복사·멀티파트 완료가 만드는 새 버전의 id. 켜져 있을 때만 새 id, 아니면 null 버전을 바꾼다. */
    public static VersionId versionForWrite(VersioningStatus status) {
        return status == VersioningStatus.ENABLED ? VersionId.generate() : VersionId.NULL;
    }

    /**
     * versionId 없는 DELETE 가 남기는 삭제 표시. 꺼진 버킷이면 비어 있다 — null 버전을 그냥 지운다.
     */
    public static Optional<DeleteMarker> markerForDelete(VersioningStatus status, ObjectLocator locator, Instant now) {
        return switch (status) {
            case UNVERSIONED -> Optional.empty();
            case ENABLED -> Optional.of(new DeleteMarker(locator, VersionId.generate(), now));
            case SUSPENDED -> Optional.of(new DeleteMarker(locator, VersionId.NULL, now));
        };
    }
}
