package minidrive.objstore.domain.multipart;

import java.time.Instant;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectMetadata;

/** 진행 중인 멀티파트 업로드. 완료되면 target 에 metadata 를 가진 객체가 된다. */
public record MultipartUpload(UploadId id, ObjectLocator target, ObjectMetadata metadata, Instant initiatedAt) {
}
