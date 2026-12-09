package minidrive.objstore.domain.object;

import java.util.Objects;
import java.util.UUID;

/**
 * blob 의 주소 = (복제 그룹, UUID) (spec/objstore-design.md 10.2절).
 *
 * <p>UUID 는 데이터 노드가 붙이고, 그룹은 배치 서비스가 쓰기마다 정한다. 위치를 찾을 때는 그룹 → 구성원 노드만
 * 알면 되므로 blob 마다 위치를 적지 않고, 노드가 바뀌어도 메타데이터를 고치지 않는다. 3차 전(단일 노드) 데이터는 그룹 1 이다.
 */
public record BlobId(int group, UUID value) {

    /** 3차 전 단일 노드 데이터가 속하는 그룹. */
    public static final int LEGACY_GROUP = 1;

    public BlobId {
        Objects.requireNonNull(value);
        if (group < 1) {
            throw new IllegalArgumentException("그룹은 1 이상이어야 한다: " + group);
        }
    }

    /** 데이터 노드 경로에 쓰는 UUID 문자열. */
    @Override
    public String toString() {
        return value.toString();
    }
}
