package minidrive.objstore.adapter.out.persistence;

import jakarta.persistence.Column;
import jakarta.persistence.Entity;
import jakarta.persistence.EnumType;
import jakarta.persistence.Enumerated;
import jakarta.persistence.GeneratedValue;
import jakarta.persistence.GenerationType;
import jakarta.persistence.Id;
import jakarta.persistence.Table;
import java.time.Instant;
import minidrive.objstore.domain.bucket.Bucket;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.bucket.VersioningStatus;

@Entity
@Table(name = "buckets")
class BucketEntity {

    @Id
    @GeneratedValue(strategy = GenerationType.IDENTITY)
    private Long id;

    @Column(nullable = false, unique = true)
    private String name;

    @Column(name = "created_at", nullable = false)
    private Instant createdAt;

    @Enumerated(EnumType.STRING)
    @Column(nullable = false)
    private VersioningStatus versioning;

    protected BucketEntity() {
    }

    static BucketEntity from(Bucket bucket) {
        BucketEntity entity = new BucketEntity();
        entity.name = bucket.name().value();
        entity.createdAt = bucket.createdAt();
        entity.versioning = bucket.versioning();
        return entity;
    }

    Long id() {
        return id;
    }

    void changeVersioning(VersioningStatus status) {
        versioning = status;
    }

    Bucket toDomain() {
        return new Bucket(new BucketName(name), createdAt, versioning);
    }
}
