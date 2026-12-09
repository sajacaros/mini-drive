package erasure

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"
)

func TestFieldAxioms(t *testing.T) {
	for a := 1; a < 256; a++ {
		if gfMul(byte(a), gfInv(byte(a))) != 1 {
			t.Fatalf("%d · %d⁻¹ ≠ 1", a, a)
		}
		for b := 0; b < 256; b += 7 {
			if gfMul(byte(a), byte(b)) != gfMul(byte(b), byte(a)) {
				t.Fatal("곱셈 교환법칙")
			}
			// 분배법칙: a(b+c) = ab + ac
			c := byte(b * 3)
			if gfMul(byte(a), byte(b)^c) != gfMul(byte(a), byte(b))^gfMul(byte(a), c) {
				t.Fatal("분배법칙")
			}
		}
	}
}

func shards(t *testing.T, c *Codec, size int) ([][]byte, [][]byte) {
	t.Helper()
	data := make([][]byte, c.k)
	for i := range data {
		data[i] = make([]byte, size)
		rand.Read(data[i])
	}
	parity := make([][]byte, c.m)
	for i := range parity {
		parity[i] = make([]byte, size)
	}
	c.Encode(data, parity)
	return data, parity
}

// 6조각 중 1~2개를 잃는 모든 경우(6 + 15 = 21)에서 원래 조각이 그대로 복원된다. a=-1 은 "하나만 잃음" 이다.
func TestReconstructEveryLossPattern(t *testing.T) {
	c, _ := New(4, 2)
	for _, size := range []int{1, 7, 4096} {
		data, parity := shards(t, c, size)
		original := append(append([][]byte{}, data...), parity...)
		patterns := 0
		for a := -1; a < 6; a++ {
			for b := a + 1; b < 6; b++ {
				lost := map[int]bool{b: true}
				if a >= 0 {
					lost[a] = true
				}
				work := make([][]byte, 6)
				present := make([]bool, 6)
				for i := range work {
					work[i] = make([]byte, size)
					if !lost[i] {
						copy(work[i], original[i])
						present[i] = true
					}
				}
				if err := c.Reconstruct(work, present); err != nil {
					t.Fatalf("잃은 조각 %v: %v", lost, err)
				}
				for i := range work {
					if !bytes.Equal(work[i], original[i]) {
						t.Fatalf("크기 %d, 잃은 조각 %v: 조각 %d 가 다르다", size, lost, i)
					}
				}
				patterns++
			}
		}
		if patterns != 21 { // 하나 잃음 6 + 둘 잃음 15
			t.Fatalf("경우의 수 %d", patterns)
		}
	}
}

func TestThreeLostShardsCannotBeRecovered(t *testing.T) {
	c, _ := New(4, 2)
	data, parity := shards(t, c, 16)
	all := append(append([][]byte{}, data...), parity...)
	present := []bool{false, true, false, true, false, true}
	if err := c.Reconstruct(all, present); !errors.Is(err, ErrTooFewShards) {
		t.Fatalf("%v", err)
	}
}

func TestShardSize(t *testing.T) {
	for _, tc := range []struct{ length, want int64 }{{0, 0}, {1, 1}, {4, 1}, {5, 2}, {10 << 20, 10 << 20 / 4}} {
		if got := ShardSize(tc.length, 4); got != tc.want {
			t.Errorf("ShardSize(%d)=%d", tc.length, got)
		}
	}
}

func BenchmarkEncode4MiB(b *testing.B) {
	c, _ := New(4, 2)
	data := make([][]byte, 4)
	for i := range data {
		data[i] = make([]byte, 1<<20)
		rand.Read(data[i])
	}
	parity := [][]byte{make([]byte, 1<<20), make([]byte, 1<<20)}
	b.SetBytes(4 << 20)
	for b.Loop() {
		c.Encode(data, parity)
	}
}
