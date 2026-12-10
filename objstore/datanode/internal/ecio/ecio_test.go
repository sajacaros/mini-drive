package ecio

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

// 닿지 않는다고 알려진 조각은 한꺼번에 시도한다 — 연결 제한이 조각 수만큼 쌓이지 않게(8+4, 다섯 손실 → 503 까지 8초였다).
func TestReconstructTriesHintedShardsConcurrently(t *testing.T) {
	codec, err := CodecFor(8, 4)
	if err != nil {
		t.Fatal(err)
	}
	const delay = 300 * time.Millisecond
	down := map[int]bool{1: true, 2: true, 3: true, 4: true, 5: true}
	fetch := func(ctx context.Context, shard int, start, end int64) (io.ReadCloser, error) {
		if down[shard] {
			time.Sleep(delay) // 멈춘 노드의 연결 제한
			return nil, errors.New("닿지 않는다")
		}
		return io.NopCloser(io.LimitReader(zeroReader{}, end-start)), nil
	}
	hints := Hints{2: true, 3: true, 4: true, 5: true}
	began := time.Now()
	if _, err := Reconstruct(context.Background(), codec, fetch, hints, 1, 0, 10); err == nil {
		t.Fatal("조각 다섯을 잃으면 복원할 수 없다")
	}
	// 힌트 없는 조각 1 은 읽으려는 바로 그 조각이라 시도하지 않는다. 힌트 넷을 하나씩 하면 4×delay
	if took := time.Since(began); took > 2*delay {
		t.Fatalf("힌트 조각을 하나씩 시도했다(%v)", took)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}
