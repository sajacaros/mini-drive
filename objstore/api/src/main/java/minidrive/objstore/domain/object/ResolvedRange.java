package minidrive.objstore.domain.object;

/** 객체 크기에 맞춰 확정된 범위 [start, endExclusive). */
public record ResolvedRange(long start, long endExclusive, long totalSize) {

    public static ResolvedRange whole(long size) {
        return new ResolvedRange(0, size, size);
    }

    public long length() {
        return endExclusive - start;
    }

    public boolean isWhole() {
        return start == 0 && endExclusive == totalSize;
    }
}
