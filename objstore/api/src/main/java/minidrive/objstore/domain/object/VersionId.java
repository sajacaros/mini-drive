package minidrive.objstore.domain.object;

import java.util.UUID;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;

/**
 * 객체 버전 id. 버전을 켜지 않은 버킷(또는 일시 중지 중)의 객체는 S3 처럼 "null" 버전 하나를 갖는다.
 * 클라이언트에는 불투명한 문자열이다 — 순서는 메타데이터 저장소의 행 순서가 정한다.
 */
public record VersionId(String value) {

    public static final VersionId NULL = new VersionId("null");

    public VersionId {
        if (value == null || value.isBlank()) {
            throw new ObjstoreException(ErrorType.INVALID_ARGUMENT, "versionId 가 비었다");
        }
    }

    public static VersionId generate() {
        return new VersionId(UUID.randomUUID().toString().replace("-", ""));
    }

    public boolean isNull() {
        return equals(NULL);
    }

    @Override
    public String toString() {
        return value;
    }
}
