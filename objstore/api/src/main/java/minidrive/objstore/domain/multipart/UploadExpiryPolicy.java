package minidrive.objstore.domain.multipart;

import java.time.Duration;
import java.time.Instant;
import java.util.Objects;

/**
 * 끝나지 않은 멀티파트 업로드를 얼마나 기다릴지(S3 수명 주기의 AbortIncompleteMultipartUpload 와 같은 일).
 * Mini Drive 의 재개 세션(24h)보다 넉넉해야 사용자가 이어 올릴 수 있는 업로드를 지우지 않는다.
 */
public record UploadExpiryPolicy(Duration maxAge) {

    public UploadExpiryPolicy {
        Objects.requireNonNull(maxAge);
        if (maxAge.isNegative()) {
            throw new IllegalArgumentException("maxAge 는 0 이상이어야 한다");
        }
    }

    /** 이 시각보다 먼저 시작한 업로드는 만료다. */
    public Instant expiredBefore(Instant now) {
        return now.minus(maxAge);
    }
}
