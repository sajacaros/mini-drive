package minidrive.objstore.application.port.in;

public interface GarbageCollectionUseCase {

    /** 한 번 돈다. 다른 인스턴스가 이미 돌고 있으면 아무것도 하지 않고 skipped 로 돌려준다. */
    Report collect();

    /**
     * @param scanned      살펴본 blob 수
     * @param newCandidates 새로 후보가 된 수
     * @param revived      후보였다가 다시 쓰이게 된 수
     * @param deleted      지운 수
     */
    record Report(boolean skipped, int scanned, int newCandidates, int revived, int deleted) {

        public static Report skippedRun() {
            return new Report(true, 0, 0, 0, 0);
        }
    }
}
