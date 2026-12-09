package minidrive.objstore.adapter.out.persistence;

import jakarta.persistence.Column;
import jakarta.persistence.Embeddable;
import java.util.List;
import java.util.UUID;
import minidrive.objstore.domain.object.BlobId;
import minidrive.objstore.domain.object.Segment;
import minidrive.objstore.domain.object.Segments;

@Embeddable
class SegmentEmbeddable {

    @Column(name = "group_id", nullable = false)
    private int groupId;

    @Column(name = "blob_id", nullable = false)
    private UUID blobId;

    @Column(name = "blob_offset", nullable = false)
    private long blobOffset;

    @Column(name = "length", nullable = false)
    private long length;

    protected SegmentEmbeddable() {
    }

    private SegmentEmbeddable(int groupId, UUID blobId, long blobOffset, long length) {
        this.groupId = groupId;
        this.blobId = blobId;
        this.blobOffset = blobOffset;
        this.length = length;
    }

    static List<SegmentEmbeddable> from(Segments segments) {
        return segments.items().stream()
                .map(s -> new SegmentEmbeddable(s.blobId().group(), s.blobId().value(), s.offset(), s.length()))
                .toList();
    }

    static Segments toDomain(List<SegmentEmbeddable> rows) {
        return new Segments(rows.stream()
                .map(r -> new Segment(new BlobId(r.groupId, r.blobId), r.blobOffset, r.length))
                .toList());
    }
}
