package minidrive.objstore.domain.object;

import java.nio.charset.StandardCharsets;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;

/** 객체 이름. S3 처럼 UTF-8 로 1~1024 바이트. */
public record ObjectKey(String value) {

    private static final int MAX_BYTES = 1024;

    public ObjectKey {
        if (value == null || value.isEmpty() || value.getBytes(StandardCharsets.UTF_8).length > MAX_BYTES) {
            throw new ObjstoreException(ErrorType.INVALID_KEY, "객체 키는 1~1024 바이트여야 한다");
        }
    }

    @Override
    public String toString() {
        return value;
    }
}
