package minidrive.objstore.domain.object;

/**
 * API 스트라이프(spec/objstore-design.md 4.4절). 클라이언트가 보낸 본문(단일 PUT 본문·멀티파트 파트 하나)을
 * size 바이트마다 잘라 각각 blob 으로 쓴다 — 클라이언트가 얼마나 큰 단위로 보내든 blob 은 size 를 넘지 않는다
 * (Ceph RGW 의 4 MiB 스트라이프와 같은 생각).
 *
 * <p>상한은 데이터 노드의 "내주기 전 통째 검증" 상한(VerifyMax, datanode store.Options 기본 16 MiB)이다. 모든 blob 이
 * 그 이하여야 읽기 검증(3.5절)이 늘 적용된다. 데이터 노드도 그보다 큰 새 blob 을 413 으로 거절하므로, 이 값을 키우면
 * 첫 쓰기에서 곧바로 드러난다. 하한은 세그먼트 수를 묶어 두려는 것이다(5 GiB 본문 → 1 MiB 면 5,120개).
 */
public record StripePolicy(long size) {

    public static final long MIN_SIZE = 1L << 20;
    /** 데이터 노드 VerifyMax 기본값(objstore/datanode/internal/store/store.go)과 같아야 한다. */
    public static final long DATANODE_VERIFY_MAX = 16L << 20;
    public static final long DEFAULT_SIZE = 8L << 20;

    public StripePolicy {
        if (size < MIN_SIZE || size > DATANODE_VERIFY_MAX) {
            throw new IllegalArgumentException(
                    "스트라이프 크기 %d 바이트는 %d ~ %d(데이터 노드 검증 상한) 사이여야 한다".formatted(size, MIN_SIZE, DATANODE_VERIFY_MAX));
        }
    }

    public static StripePolicy defaults() {
        return new StripePolicy(DEFAULT_SIZE);
    }
}
