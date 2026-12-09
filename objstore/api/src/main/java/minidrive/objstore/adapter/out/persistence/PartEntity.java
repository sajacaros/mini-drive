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
import minidrive.objstore.domain.multipart.Part;
import minidrive.objstore.domain.multipart.PartNumber;
import minidrive.objstore.domain.object.ETag;

@Entity
@Table(name = "multipart_parts")
class PartEntity {

    @Id
    @GeneratedValue(strategy = GenerationType.IDENTITY)
    private Long id;

    /** multipart_uploads.id (업로드의 내부 키). */
    @Column(name = "upload_id", nullable = false)
    private Long uploadPk;

    @Column(name = "part_number", nullable = false)
    private int partNumber;

    @Column(nullable = false)
    private String etag;

    @Column(nullable = false)
    private long size;

    @Column(name = "last_modified", nullable = false)
    private Instant lastModified;

    @ElementCollection
    @CollectionTable(name = "part_segments", joinColumns = @JoinColumn(name = "part_id"))
    @OrderColumn(name = "seq")
    private List<SegmentEmbeddable> segments = new ArrayList<>();

    protected PartEntity() {
    }

    static PartEntity create(Long uploadPk, Part part) {
        PartEntity entity = new PartEntity();
        entity.uploadPk = uploadPk;
        entity.partNumber = part.number().value();
        entity.overwriteWith(part);
        return entity;
    }

    void overwriteWith(Part part) {
        etag = part.etag().value();
        size = part.size();
        lastModified = part.lastModified();
        segments.clear();
        segments.addAll(SegmentEmbeddable.from(part.segments()));
    }

    Part toDomain() {
        return new Part(new PartNumber(partNumber), new ETag(etag), SegmentEmbeddable.toDomain(segments), lastModified);
    }
}
