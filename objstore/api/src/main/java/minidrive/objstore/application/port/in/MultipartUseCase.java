package minidrive.objstore.application.port.in;

import java.util.List;
import java.util.Optional;
import minidrive.objstore.domain.multipart.CompletedPart;
import minidrive.objstore.domain.multipart.MultipartUpload;
import minidrive.objstore.domain.multipart.Part;
import minidrive.objstore.domain.multipart.PartNumber;
import minidrive.objstore.domain.multipart.UploadId;
import minidrive.objstore.domain.object.ByteRange;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectMetadata;
import minidrive.objstore.domain.object.StoredObject;
import minidrive.objstore.domain.object.VersionId;

public interface MultipartUseCase {

    MultipartUpload initiate(ObjectLocator target, ObjectMetadata metadata);

    /** 같은 번호로 다시 올리면 덮어쓴다(재시도). */
    Part uploadPart(ObjectLocator target, UploadId uploadId, PartNumber number, BodyStream body);

    /** 다른 객체(또는 그 범위)를 파트로 쓴다. 바이트를 옮기지 않는다. */
    Part uploadPartCopy(ObjectLocator target, UploadId uploadId, PartNumber number,
                        ObjectLocator source, Optional<VersionId> sourceVersion, Optional<ByteRange> sourceRange);

    PartsPage listParts(ObjectLocator target, UploadId uploadId, int afterPartNumber, int maxParts);

    StoredObject complete(ObjectLocator target, UploadId uploadId, List<CompletedPart> parts);

    void abort(ObjectLocator target, UploadId uploadId);

    /** @param nextMarker 잘렸으면 다음 요청의 part-number-marker */
    record PartsPage(List<Part> parts, Optional<Integer> nextMarker) {
    }
}
