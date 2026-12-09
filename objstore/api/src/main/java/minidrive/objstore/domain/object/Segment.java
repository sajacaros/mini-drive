package minidrive.objstore.domain.object;

import java.util.Objects;

/** blob 안의 연속된 바이트 구간. 객체 데이터는 세그먼트를 순서대로 이어 붙인 것이다. */
public record Segment(BlobId blobId, long offset, long length) {

    public Segment {
        Objects.requireNonNull(blobId);
        if (offset < 0 || length < 0) {
            throw new IllegalArgumentException("세그먼트 위치와 길이는 0 이상이어야 한다");
        }
    }

    public static Segment wholeBlob(BlobId blobId, long length) {
        return new Segment(blobId, 0, length);
    }

    /** 이 세그먼트 안의 [from, to) 부분. */
    Segment sub(long from, long to) {
        return new Segment(blobId, offset + from, to - from);
    }
}
