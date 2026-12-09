package minidrive.objstore.domain;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import java.time.Instant;
import java.util.List;
import java.util.UUID;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.multipart.CompletedPart;
import minidrive.objstore.domain.multipart.MultipartAssembly;
import minidrive.objstore.domain.multipart.Part;
import minidrive.objstore.domain.multipart.PartNumber;
import minidrive.objstore.domain.object.BlobId;
import minidrive.objstore.domain.object.ETag;
import minidrive.objstore.domain.object.Segment;
import minidrive.objstore.domain.object.Segments;
import org.junit.jupiter.api.Test;

class MultipartAssemblyTest {

    private static final long MIB = 1024 * 1024;

    private static Part part(int number, long size, String etag) {
        return new Part(new PartNumber(number), new ETag(etag),
                Segments.of(Segment.wholeBlob(new BlobId(BlobId.LEGACY_GROUP, UUID.randomUUID()), size)), Instant.EPOCH);
    }

    private static CompletedPart wanted(int number, String etag) {
        return new CompletedPart(new PartNumber(number), new ETag(etag));
    }

    private final List<Part> uploaded = List.of(
            part(1, 5 * MIB, "aa"), part(2, 5 * MIB, "bb"), part(3, 10, "cc"), part(4, 1, "dd"));

    @Test
    void 요청한_파트의_세그먼트를_순서대로_잇는다() {
        MultipartAssembly.Result result = MultipartAssembly.assemble(uploaded,
                List.of(wanted(1, "aa"), wanted(2, "bb"), wanted(3, "cc")));
        assertThat(result.segments().totalLength()).isEqualTo(10 * MIB + 10);
        assertThat(result.segments().items()).hasSize(3);
        assertThat(result.etag().value()).endsWith("-3");
    }

    @Test
    void 올렸지만_요청하지_않은_파트는_빠진다() {
        MultipartAssembly.Result result = MultipartAssembly.assemble(uploaded, List.of(wanted(1, "aa"), wanted(4, "dd")));
        assertThat(result.segments().totalLength()).isEqualTo(5 * MIB + 1);
    }

    @Test
    void 규칙_위반() {
        assertRejected(List.of(wanted(2, "bb"), wanted(1, "aa")), ErrorType.INVALID_PART_ORDER);
        assertRejected(List.of(wanted(1, "aa"), wanted(1, "aa")), ErrorType.INVALID_PART_ORDER);
        assertRejected(List.of(wanted(1, "zz")), ErrorType.INVALID_PART);
        assertRejected(List.of(wanted(9, "aa")), ErrorType.INVALID_PART);
        assertRejected(List.of(wanted(3, "cc"), wanted(4, "dd")), ErrorType.PART_TOO_SMALL);
        assertRejected(List.of(), ErrorType.INVALID_ARGUMENT);
    }

    private void assertRejected(List<CompletedPart> requested, ErrorType expected) {
        assertThatThrownBy(() -> MultipartAssembly.assemble(uploaded, requested))
                .isInstanceOfSatisfying(ObjstoreException.class, e -> assertThat(e.type()).isEqualTo(expected));
    }
}
