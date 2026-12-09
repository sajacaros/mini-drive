package minidrive.objstore.adapter.out.persistence;

import jakarta.persistence.Column;
import jakarta.persistence.Entity;
import jakarta.persistence.Id;
import jakarta.persistence.Table;
import java.time.Instant;
import java.util.UUID;
import minidrive.objstore.domain.gc.GarbageCandidate;
import minidrive.objstore.domain.object.BlobId;

@Entity
@Table(name = "gc_candidates")
class GarbageCandidateEntity {

    @Id
    @Column(name = "blob_id")
    private UUID blobId;

    @Column(name = "group_id", nullable = false)
    private int groupId;

    @Column(name = "first_seen_at", nullable = false)
    private Instant firstSeenAt;

    protected GarbageCandidateEntity() {
    }

    GarbageCandidateEntity(BlobId blob, Instant firstSeenAt) {
        this.blobId = blob.value();
        this.groupId = blob.group();
        this.firstSeenAt = firstSeenAt;
    }

    GarbageCandidate toDomain() {
        return new GarbageCandidate(new BlobId(groupId, blobId), firstSeenAt);
    }
}
