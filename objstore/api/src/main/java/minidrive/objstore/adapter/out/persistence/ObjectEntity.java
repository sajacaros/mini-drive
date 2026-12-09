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
import minidrive.objstore.domain.listing.VersionEntry;
import minidrive.objstore.domain.object.DeleteMarker;
import minidrive.objstore.domain.object.ETag;
import minidrive.objstore.domain.object.ObjectKey;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectMetadata;
import minidrive.objstore.domain.object.ObjectSummary;
import minidrive.objstore.domain.object.ObjectVersion;
import minidrive.objstore.domain.object.StoredObject;
import minidrive.objstore.domain.object.VersionId;
import org.hibernate.annotations.JdbcTypeCode;
import org.hibernate.type.SqlTypes;

/** 객체 버전 하나(데이터 버전 또는 삭제 표시). 행 id 순서가 같은 키 안의 버전 순서다. */
@Entity
@Table(name = "objects")
class ObjectEntity {

    @Id
    @GeneratedValue(strategy = GenerationType.IDENTITY)
    private Long id;

    @Column(name = "bucket_id", nullable = false)
    private Long bucketId;

    @Column(name = "object_key", nullable = false)
    private String key;

    @Column(name = "version_id", nullable = false)
    private String versionId;

    @Column(name = "is_latest", nullable = false)
    private boolean latest;

    @Column(name = "is_delete_marker", nullable = false)
    private boolean deleteMarker;

    @Column(nullable = false)
    private long size;

    private String etag;

    @Column(name = "content_type")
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

    /** 새 최신 버전으로 만든다. */
    static ObjectEntity latest(Long bucketId, ObjectVersion version) {
        ObjectEntity entity = new ObjectEntity();
        entity.bucketId = bucketId;
        entity.key = version.locator().key().value();
        entity.versionId = version.versionId().value();
        entity.latest = true;
        entity.lastModified = version.lastModified();
        entity.userMetadata = Map.of();
        switch (version) {
            case StoredObject object -> {
                entity.size = object.size();
                entity.etag = object.etag().value();
                entity.contentType = object.metadata().contentType();
                entity.userMetadata = object.metadata().userMetadata();
                entity.segments.addAll(SegmentEmbeddable.from(object.segments()));
            }
            case DeleteMarker marker -> entity.deleteMarker = true;
        }
        return entity;
    }

    boolean isLatest() {
        return latest;
    }

    Long id() {
        return id;
    }

    void promoteToLatest() {
        latest = true;
    }

    ObjectVersion toDomain(BucketName bucket) {
        ObjectLocator locator = new ObjectLocator(bucket, new ObjectKey(key));
        if (deleteMarker) {
            return new DeleteMarker(locator, new VersionId(versionId), lastModified);
        }
        return new StoredObject(
                locator,
                new VersionId(versionId),
                new ETag(etag),
                new ObjectMetadata(contentType, userMetadata),
                lastModified,
                SegmentEmbeddable.toDomain(segments));
    }

    ObjectSummary toSummary() {
        return new ObjectSummary(new ObjectKey(key), size, new ETag(etag), lastModified);
    }

    VersionEntry toVersionEntry() {
        return new VersionEntry(new ObjectKey(key), new VersionId(versionId), latest, deleteMarker,
                deleteMarker ? null : new ETag(etag), size, lastModified);
    }
}
