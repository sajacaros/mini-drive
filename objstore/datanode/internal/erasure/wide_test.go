package erasure

import (
	"bytes"
	"testing"
)

// 8+4 (교재 그림 16): 12조각 중 아무 4개까지 잃어도 원래 조각이 그대로 복원된다 — 1~4개 손실의 모든 경우
// (12 + 66 + 220 + 495 = 793). 다섯을 잃으면 복원하지 못한다.
func TestEightPlusFourReconstructsEveryLossOfUpToFour(t *testing.T) {
	c, err := New(8, 4)
	if err != nil {
		t.Fatal(err)
	}
	const n, size = 12, 257
	data, parity := shards(t, c, size)
	original := append(append([][]byte{}, data...), parity...)
	patterns := 0
	for mask := 1; mask < 1<<n; mask++ {
		lostCount := 0
		for i := 0; i < n; i++ {
			if mask&(1<<i) != 0 {
				lostCount++
			}
		}
		if lostCount > 4 {
			continue
		}
		work := make([][]byte, n)
		present := make([]bool, n)
		for i := range work {
			work[i] = make([]byte, size)
			if mask&(1<<i) == 0 {
				copy(work[i], original[i])
				present[i] = true
			}
		}
		if err := c.Reconstruct(work, present); err != nil {
			t.Fatalf("손실 %012b: %v", mask, err)
		}
		for i := range work {
			if !bytes.Equal(work[i], original[i]) {
				t.Fatalf("손실 %012b: 조각 %d 가 다르다", mask, i)
			}
		}
		patterns++
	}
	if patterns != 793 {
		t.Fatalf("손실 경우 %d 개", patterns)
	}
	present := make([]bool, n)
	for i := 5; i < n; i++ {
		present[i] = true // 0~4 다섯을 잃었다
	}
	work := make([][]byte, n)
	for i := range work {
		work[i] = make([]byte, size)
	}
	if err := c.Reconstruct(work, present); err != ErrTooFewShards {
		t.Fatalf("다섯 손실 %v", err)
	}
}
