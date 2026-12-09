package erasure

// ShardSize 는 length 바이트 blob 을 k 조각으로 나눌 때 조각 하나의 크기다(⌈length/k⌉, 끝 조각은 0 으로 채운다).
func ShardSize(length int64, k int) int64 {
	return (length + int64(k) - 1) / int64(k)
}
