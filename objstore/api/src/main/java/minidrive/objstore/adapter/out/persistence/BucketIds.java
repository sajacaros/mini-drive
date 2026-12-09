package minidrive.objstore.adapter.out.persistence;

import java.util.Optional;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import org.springframework.stereotype.Component;

/** 버킷 이름을 내부 키로 바꾼다. 다른 표의 외래 키가 이 값을 쓴다. */
@Component
class BucketIds {

    private final BucketJpaRepository buckets;

    BucketIds(BucketJpaRepository buckets) {
        this.buckets = buckets;
    }

    Optional<Long> find(BucketName name) {
        return buckets.findByName(name.value()).map(BucketEntity::id);
    }

    Long require(BucketName name) {
        return find(name).orElseThrow(() -> new ObjstoreException(ErrorType.BUCKET_NOT_FOUND, "버킷이 없다: " + name));
    }
}
