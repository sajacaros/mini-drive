package minidrive.objstore.application.port.in;

import java.io.InputStream;
import java.util.List;
import java.util.Optional;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.object.ObjectKey;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectMetadata;
import minidrive.objstore.domain.object.ResolvedRange;
import minidrive.objstore.domain.object.StoredObject;
import minidrive.objstore.domain.object.VersionId;

public interface ObjectUseCase {

    /** 버킷 버전 상태에 따라 새 버전이 되거나 null 버전을 바꾼다. */
    StoredObject put(ObjectLocator target, ObjectMetadata metadata, BodyStream body);

    /**
     * 객체(버전) 메타데이터와 데이터 위치. 버전을 주지 않으면 최신.
     * 없으면 OBJECT_NOT_FOUND·VERSION_NOT_FOUND, 삭제 표시면 OBJECT_DELETED·VERSION_IS_DELETE_MARKER.
     */
    StoredObject head(ObjectLocator locator, Optional<VersionId> versionId);

    /**
     * head 로 얻은 객체의 데이터를 연다. 세그먼트를 그때 붙잡아 두므로 그 사이 덮어써져도 head 시점의
     * 내용을 읽는다. 반환한 스트림은 호출자가 닫는다.
     */
    InputStream openContent(StoredObject object, ResolvedRange range);

    /** 버전을 주면 그 버전을 영구 삭제, 안 주면 버킷 상태에 따라 지우거나 삭제 표시를 남긴다. 없어도 성공이다. */
    DeleteResult delete(ObjectLocator locator, Optional<VersionId> versionId);

    List<DeleteOutcome> deleteAll(BucketName bucket, List<DeleteTarget> targets);

    /** @param replaceMetadata 비어 있으면 원본 메타데이터를 그대로 쓴다(COPY 지시). */
    StoredObject copy(ObjectLocator source, Optional<VersionId> sourceVersion, ObjectLocator target,
                      Optional<ObjectMetadata> replaceMetadata);

    /**
     * @param versionId    지운 버전이나 새로 생긴 삭제 표시의 id(null 버전이면 비어 있다)
     * @param deleteMarker 지운 것이 삭제 표시였거나, 삭제 표시가 새로 생겼다
     */
    record DeleteResult(Optional<VersionId> versionId, boolean deleteMarker) {
    }

    record DeleteTarget(ObjectKey key, Optional<VersionId> versionId) {
    }

    record DeleteOutcome(DeleteTarget target, Optional<DeleteResult> result, Optional<String> failure) {
    }
}
