package minidrive.objstore.domain.object;

import java.util.Objects;
import java.util.UUID;

/** 데이터 노드가 붙인 blob 의 UUID. 데이터 저장소는 객체 이름을 모르고 이 값으로만 일한다. */
public record BlobId(UUID value) {

    public BlobId {
        Objects.requireNonNull(value);
    }

    public static BlobId parse(String value) {
        return new BlobId(UUID.fromString(value));
    }

    @Override
    public String toString() {
        return value.toString();
    }
}
