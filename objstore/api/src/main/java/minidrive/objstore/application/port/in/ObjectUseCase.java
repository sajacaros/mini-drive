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

public interface ObjectUseCase {

    StoredObject put(ObjectLocator target, ObjectMetadata metadata, BodyStream body);

    /** 객체 메타데이터와 데이터 위치. 없으면 OBJECT_NOT_FOUND. */
    StoredObject head(ObjectLocator locator);

    /**
     * head 로 얻은 객체의 데이터를 연다. 세그먼트를 그때 붙잡아 두므로 그 사이 덮어써져도 head 시점의
     * 내용을 읽는다. 반환한 스트림은 호출자가 닫는다.
     */
    InputStream openContent(StoredObject object, ResolvedRange range);

    /** 없어도 성공이다(S3 시맨틱). */
    void delete(ObjectLocator locator);

    List<DeleteOutcome> deleteAll(BucketName bucket, List<ObjectKey> keys);

    /** @param replaceMetadata 비어 있으면 원본 메타데이터를 그대로 쓴다(COPY 지시). */
    StoredObject copy(ObjectLocator source, ObjectLocator target, Optional<ObjectMetadata> replaceMetadata);

    record DeleteOutcome(ObjectKey key, Optional<String> failure) {
    }
}
