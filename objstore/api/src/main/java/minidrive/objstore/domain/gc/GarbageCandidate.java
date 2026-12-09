package minidrive.objstore.domain.gc;

import java.time.Instant;
import minidrive.objstore.domain.object.BlobId;

/**
 * 아무 세그먼트도 가리키지 않는 것으로 처음 관측된 blob (spec/objstore-design.md 9.1절).
 * 유예 시간이 지나도록 계속 안 쓰여야 지운다 — 업로드·복사·읽기가 잠깐 참조를 놓는 순간을 피한다.
 */
public record GarbageCandidate(BlobId blobId, Instant firstSeenAt) {
}
