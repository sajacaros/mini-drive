package minidrive.objstore.adapter.out.persistence;

import jakarta.persistence.Column;
import jakarta.persistence.Entity;
import jakarta.persistence.GeneratedValue;
import jakarta.persistence.GenerationType;
import jakarta.persistence.Id;
import jakarta.persistence.Table;
import java.time.Instant;
import java.util.Map;
import minidrive.objstore.domain.multipart.MultipartUpload;
import minidrive.objstore.domain.multipart.UploadId;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectMetadata;
import org.hibernate.annotations.JdbcTypeCode;
import org.hibernate.type.SqlTypes;

@Entity
@Table(name = "multipart_uploads")
class MultipartUploadEntity {

    @Id
    @GeneratedValue(strategy = GenerationType.IDENTITY)
    private Long id;

    @Column(name = "upload_id", nullable = false, unique = true)
    private String uploadId;

    @Column(name = "bucket_id", nullable = false)
    private Long bucketId;

    @Column(name = "object_key", nullable = false)
    private String key;

    @Column(name = "content_type", nullable = false)
    private String contentType;

    @JdbcTypeCode(SqlTypes.JSON)
    @Column(name = "user_metadata", nullable = false)
    private Map<String, String> userMetadata;

    @Column(name = "initiated_at", nullable = false)
    private Instant initiatedAt;

    protected MultipartUploadEntity() {
    }

    static MultipartUploadEntity create(Long bucketId, MultipartUpload upload) {
        MultipartUploadEntity entity = new MultipartUploadEntity();
        entity.uploadId = upload.id().value();
        entity.bucketId = bucketId;
        entity.key = upload.target().key().value();
        entity.contentType = upload.metadata().contentType();
        entity.userMetadata = upload.metadata().userMetadata();
        entity.initiatedAt = upload.initiatedAt();
        return entity;
    }

    Long id() {
        return id;
    }

    boolean isFor(Long bucketId, String key) {
        return this.bucketId.equals(bucketId) && this.key.equals(key);
    }

    MultipartUpload toDomain(ObjectLocator target) {
        return new MultipartUpload(new UploadId(uploadId), target, new ObjectMetadata(contentType, userMetadata), initiatedAt);
    }
}
