package minidrive.objstore.application.port.out;

import java.time.Instant;
import java.util.List;
import java.util.Optional;
import minidrive.objstore.domain.multipart.MultipartUpload;
import minidrive.objstore.domain.multipart.Part;
import minidrive.objstore.domain.multipart.UploadId;
import minidrive.objstore.domain.object.ObjectLocator;

public interface MultipartRepository {

    void create(MultipartUpload upload);

    /** target 으로 시작한 업로드만 찾는다(다른 키의 uploadId 로는 찾을 수 없다). */
    Optional<MultipartUpload> find(UploadId id, ObjectLocator target);

    /** 완료·중단과 겹치지 않게 업로드를 잠그고 찾는다. 트랜잭션 안에서 부른다. */
    Optional<MultipartUpload> findForUpdate(UploadId id, ObjectLocator target);

    /** 업로드를 잠그고 파트를 저장한다(같은 번호는 교체). 업로드가 없으면 UPLOAD_NOT_FOUND. */
    void savePart(UploadId id, ObjectLocator target, Part part);

    /** 파트 번호 오름차순으로 afterPartNumber 다음부터 limit 개까지. */
    List<Part> findParts(UploadId id, int afterPartNumber, int limit);

    void delete(UploadId id);

    /** initiatedBefore 이전에 시작한 업로드를 오래된 순으로 limit 개까지. */
    List<UploadId> findInitiatedBefore(Instant initiatedBefore, int limit);
}
