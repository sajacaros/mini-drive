package minidrive.objstore.application.service;

import java.time.Clock;
import java.time.Instant;
import java.util.List;
import minidrive.objstore.application.port.in.UploadExpiryUseCase;
import minidrive.objstore.application.port.out.ExclusiveRunner;
import minidrive.objstore.application.port.out.MultipartRepository;
import minidrive.objstore.domain.multipart.UploadExpiryPolicy;
import minidrive.objstore.domain.multipart.UploadId;
import org.springframework.stereotype.Service;

/**
 * 버려진 멀티파트 업로드를 중단한다. 중단하면 파트를 가리키던 세그먼트가 사라져, 다음 쓰레기 수집이
 * 파트 blob 을 후보로 잡는다. 만료 직전까지 올라오던 파트가 있으면 그 파트 저장은 UPLOAD_NOT_FOUND 로
 * 실패하고, 이미 쓴 blob 은 역시 쓰레기 수집이 치운다.
 */
@Service
class UploadExpiryService implements UploadExpiryUseCase {

    static final String LOCK_NAME = "objstore-upload-expiry";
    private static final int PAGE = 1000;

    private final MultipartRepository uploads;
    private final ExclusiveRunner exclusive;
    private final UploadExpiryPolicy policy;
    private final Clock clock;

    UploadExpiryService(MultipartRepository uploads, ExclusiveRunner exclusive, UploadExpiryPolicy policy, Clock clock) {
        this.uploads = uploads;
        this.exclusive = exclusive;
        this.policy = policy;
        this.clock = clock;
    }

    @Override
    public int abortExpiredUploads() {
        return exclusive.runExclusively(LOCK_NAME, this::abortNow).orElse(0);
    }

    private int abortNow() {
        Instant cutoff = policy.expiredBefore(clock.instant());
        int aborted = 0;
        while (true) {
            List<UploadId> expired = uploads.findInitiatedBefore(cutoff, PAGE);
            if (expired.isEmpty()) {
                return aborted;
            }
            expired.forEach(uploads::delete);
            aborted += expired.size();
        }
    }
}
