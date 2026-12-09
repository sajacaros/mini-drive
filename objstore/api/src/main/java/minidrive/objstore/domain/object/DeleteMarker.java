package minidrive.objstore.domain.object;

import java.time.Instant;

/**
 * 버전을 켠 버킷에서 versionId 없이 지우면 생기는 표시. 최신 버전이 삭제 표시면 객체는 없는 것으로 보이지만
 * 옛 버전은 남아 있고, 삭제 표시를 지우면 객체가 되살아난다.
 */
public record DeleteMarker(ObjectLocator locator, VersionId versionId, Instant lastModified) implements ObjectVersion {
}
