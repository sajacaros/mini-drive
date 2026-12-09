package minidrive.objstore.adapter.out.persistence;

import jakarta.persistence.CollectionTable;
import jakarta.persistence.Column;
import jakarta.persistence.ElementCollection;
import jakarta.persistence.Entity;
import jakarta.persistence.GeneratedValue;
import jakarta.persistence.GenerationType;
import jakarta.persistence.Id;
import jakarta.persistence.JoinColumn;
import jakarta.persistence.OrderColumn;
import jakarta.persistence.Table;
import java.time.Instant;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.object.ETag;
import minidrive.objstore.domain.object.ObjectKey;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectMetadata;
import minidrive.objstore.domain.object.ObjectSummary;
import minidrive.objstore.domain.object.StoredObject;
import org.hibernate.annotations.JdbcTypeCode;
import org.hibernate.type.SqlTypes;

@Entity
@Table(name = "objects")
class ObjectEntity {

    /** 버전을 켜지 않은 버킷의 객체가 갖는 버전 표기(S3 와 같음). */
    static final String NULL_VERSION = "null";

    @Id
    @GeneratedValue(strategy = GenerationType.IDENTITY)
    private Long id;

    @Column(name = "bucket_id", nullable = false)
    private Long bucketId;

    @Column(name = "object_key", nullable = false)
    private String key;

    @Column(name = "version_id", nullable = false)
    private String versionId;

    @Column(nullable = false)
    private long size;

    @Column(nullable = false)
    private String etag;

    @Column(name = "content_type", nullable = false)
    private String contentType;

    @JdbcTypeCode(SqlTypes.JSON)
    @Column(name = "user_metadata", nullable = false)
    private Map<String, String> userMetadata;

    @Column(name = "last_modified", nullable = false)
    private Instant lastModified;

    @ElementCollection
    @CollectionTable(name = "object_segments", joinColumns = @JoinColumn(name = "object_id"))
    @OrderColumn(name = "seq")
    private List<SegmentEmbeddable> segments = new ArrayList<>();

    protected ObjectEntity() {
    }

    static ObjectEntity create(Long bucketId, StoredObject object) {
        ObjectEntity entity = new ObjectEntity();
        entity.bucketId = bucketId;
        entity.key = object.locator().key().value();
        entity.versionId = NULL_VERSION;
        entity.overwriteWith(object);
        return entity;
    }

    /** 같은 키에 새 내용을 쓴다. 세그먼트 목록도 통째로 바뀐다. */
    void overwriteWith(StoredObject object) {
        size = object.size();
        etag = object.etag().value();
        contentType = object.metadata().contentType();
        userMetadata = object.metadata().userMetadata();
        lastModified = object.lastModified();
        segments.clear();
        segments.addAll(SegmentEmbeddable.from(object.segments()));
    }

    StoredObject toDomain(BucketName bucket) {
        return new StoredObject(
                new ObjectLocator(bucket, new ObjectKey(key)),
                new ETag(etag),
                new ObjectMetadata(contentType, userMetadata),
                lastModified,
                SegmentEmbeddable.toDomain(segments));
    }

    ObjectSummary toSummary() {
        return new ObjectSummary(new ObjectKey(key), size, new ETag(etag), lastModified);
    }
}
