package minidrive.objstore.domain.multipart;

import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;

/** 파트 번호. S3 규칙대로 1~10,000. */
public record PartNumber(int value) implements Comparable<PartNumber> {

    public static final int MAX = 10_000;

    public PartNumber {
        if (value < 1 || value > MAX) {
            throw new ObjstoreException(ErrorType.INVALID_PART_NUMBER, "파트 번호는 1~10000 이어야 한다: " + value);
        }
    }

    @Override
    public int compareTo(PartNumber other) {
        return Integer.compare(value, other.value);
    }
}
