package minidrive.objstore.domain.multipart;

import java.util.UUID;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;

/** 멀티파트 업로드 식별자. 클라이언트에는 불투명한 문자열이다. */
public record UploadId(String value) {

    public UploadId {
        if (value == null || value.isBlank()) {
            throw new ObjstoreException(ErrorType.UPLOAD_NOT_FOUND, "uploadId 가 비었다");
        }
    }

    public static UploadId generate() {
        return new UploadId(UUID.randomUUID().toString().replace("-", ""));
    }

    @Override
    public String toString() {
        return value;
    }
}
