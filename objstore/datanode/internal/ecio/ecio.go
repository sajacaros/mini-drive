// Package ecio 는 소거 코드 조각의 읽기·복원이다(spec/objstore-design.md 7.1절).
//
// 조각은 데이터 노드마다 하나씩 흩어져 있다. 조각 i 의 [start, end) 를 읽을 때 주인에게서 바로 읽고,
// 주인에게 닿지 못하면 다른 조각들의 같은 위치를 읽어 복원한다. 읽기(코디네이터)와 재복제(대체 구성원)가 같이 쓴다.
package ecio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/erasure"
)

// RawHeader 가 붙은 GET 은 소거 코드 조각을 복원·조립하지 않고 이 노드가 가진 조각 바이트 그대로 준다.
const RawHeader = "X-Objstore-Raw"

// ShardIndexHeader 는 조각 바이트를 줄 때 그 조각의 번호다. 읽는 쪽은 기대한 번호와 다르면 그 조각을 쓰지 않는다 —
// 구성원 자리가 바뀌었는데 노드에 다른 자리의 조각이 남아 있으면, 번호 없이 이어 붙이면 틀린 바이트를 200 으로 준다.
const ShardIndexHeader = "X-Objstore-Shard-Index"

// CorruptHeader 는 데이터 노드가 "내 사본(조각)이 손상됐다"고 답할 때(500) 붙이는 표시다(spec 3.5절). 그 조각은
// 닿지 않는 조각과 똑같이 다룬다 — 다른 k 조각으로 복원한다. 노드는 살아 있으므로 의심으로 알리지는 않는다.
const CorruptHeader = "X-Objstore-Corrupt"

// ErrCorruptShard 는 조각 주인이 자기 조각이 손상됐다고 답했다는 오류다.
var ErrCorruptShard = errors.New("조각이 손상됐다(체크섬 불일치)")

// Fetcher 는 조각 shard 의 [start, end) 를 여는 함수다(로컬이거나 원격). 닿지 못하면 오류.
type Fetcher func(ctx context.Context, shard int, start, end int64) (io.ReadCloser, error)

// UnavailableHeader 는 이미 닿지 않는다고 알려진 조각 번호(쉼표 구분)다 — 다운·의심·채우는 중인 구성원.
// API 가 클러스터 맵을 보고 싣는다. 그 조각은 바로 읽으려 하지 않고, 복원할 때도 다른 조각을 다 써 본 뒤에야 시도한다.
const UnavailableHeader = "X-Objstore-Shards-Unavailable"

// Hints 는 조각별로 닿지 않는다고 알려진지다.
type Hints map[int]bool

// ParseHints 는 UnavailableHeader 값을 읽는다. 잘못된 값은 무시한다(힌트일 뿐이다).
func ParseHints(header string) Hints {
	h := Hints{}
	for _, part := range strings.Split(header, ",") {
		var i int
		if _, err := fmt.Sscan(strings.TrimSpace(part), &i); err == nil {
			h[i] = true
		}
	}
	return h
}

// window 는 복원할 때 한 번에 다루는 조각 구간 크기다.
const window = 1 << 20

// ReadShard 는 조각 i 의 [start, end) 를 준다. 주인에게서 바로 읽고(닿지 않는다고 알려졌으면 건너뛴다),
// 실패하면 복원한다.
func ReadShard(ctx context.Context, codec *erasure.Codec, fetch Fetcher, hints Hints, i int, start, end int64) (io.ReadCloser, error) {
	if end <= start {
		return io.NopCloser(strings.NewReader("")), nil
	}
	if !hints[i] {
		if direct, err := fetch(ctx, i, start, end); err == nil {
			return direct, nil
		}
	}
	return Reconstruct(ctx, codec, fetch, hints, i, start, end)
}

// Reconstruct 는 조각 i 를 빼고 나머지 중 k 개의 같은 구간을 읽어 조각 i 의 [start, end) 를 복원한다.
// 구간을 window 씩 끊어 복원하므로 큰 조각도 메모리를 조금만 쓴다.
func Reconstruct(ctx context.Context, codec *erasure.Codec, fetch Fetcher, hints Hints, i int, start, end int64) (io.ReadCloser, error) {
	n, k := codec.TotalShards(), codec.DataShards()
	sources := make([]io.ReadCloser, n)
	opened := 0
	var errs []error
	// 닿는다고 알려진 조각부터 하나씩, 모자랄 때만 닿지 않는다고 알려진 조각을 시도한다
	var hinted []int
	for j := 0; j < n; j++ {
		if j == i {
			continue
		}
		if hints[j] {
			hinted = append(hinted, j)
			continue
		}
		if opened == k {
			continue
		}
		rc, err := fetch(ctx, j, start, end)
		if err != nil {
			errs = append(errs, fmt.Errorf("조각 %d: %w", j, err))
			continue
		}
		sources[j] = rc
		opened++
	}
	if opened < k && len(hinted) > 0 {
		// 닿지 않는다고 알려진 조각은 대개 정말 닿지 않는다 — 하나씩 시도하면 연결 제한(2초)이 그 수만큼 쌓인다
		// (E2E: 8+4 에서 조각 다섯을 잃으면 503 까지 8초). 한꺼번에 열고 필요한 만큼만 남긴다.
		results := make([]io.ReadCloser, len(hinted))
		failures := make([]error, len(hinted))
		var wg sync.WaitGroup
		for x, j := range hinted {
			wg.Add(1)
			go func() {
				defer wg.Done()
				results[x], failures[x] = fetch(ctx, j, start, end)
			}()
		}
		wg.Wait()
		for x, j := range hinted {
			switch {
			case failures[x] != nil:
				errs = append(errs, fmt.Errorf("조각 %d: %w", j, failures[x]))
			case opened < k:
				sources[j] = results[x]
				opened++
			default:
				results[x].Close() // 남는 조각
			}
		}
	}
	if opened < k {
		closeAll(sources)
		return nil, fmt.Errorf("조각 %d 를 복원할 조각이 %d 개뿐이다: %w", i, opened, errors.Join(errs...))
	}

	pr, pw := io.Pipe()
	go func() {
		defer closeAll(sources)
		buffers := make([][]byte, n)
		present := make([]bool, n)
		for p := start; p < end; p += window {
			w := min(int64(window), end-p)
			for j := range buffers {
				buffers[j] = make([]byte, w)
				present[j] = false
				if sources[j] != nil {
					if _, err := io.ReadFull(sources[j], buffers[j]); err != nil {
						pw.CloseWithError(fmt.Errorf("조각 %d 읽기: %w", j, err))
						return
					}
					present[j] = true
				}
			}
			if err := codec.Reconstruct(buffers, present); err != nil {
				pw.CloseWithError(err)
				return
			}
			if _, err := pw.Write(buffers[i]); err != nil {
				return // 읽는 쪽이 그만뒀다
			}
		}
		pw.Close()
	}()
	return pr, nil
}

func closeAll(rs []io.ReadCloser) {
	for _, r := range rs {
		if r != nil {
			r.Close()
		}
	}
}

// RemoteFetcher 는 조각 순서대로 늘어선 노드 주소 urls 에서 조각을 읽는 Fetcher 를 만든다.
// self 번째 조각은 local 로 읽는다(자기 자신에게 HTTP 를 보내지 않는다).
func RemoteFetcher(client *http.Client, token, blobID string, urls []string, self int, local Fetcher) Fetcher {
	return func(ctx context.Context, shard int, start, end int64) (io.ReadCloser, error) {
		if shard == self && local != nil {
			return local(ctx, shard, start, end)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(urls[shard], "/")+"/blobs/"+blobID, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("X-Objstore-Token", token)
		req.Header.Set(RawHeader, "1")
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end-1))
		res, err := client.Do(req)
		if err != nil {
			if ctx.Err() == nil { // 부른 쪽이 그만둔 것이 아니라 노드에 닿지 못했다
				return nil, &UnreachableError{URL: urls[shard], Err: err}
			}
			return nil, err
		}
		if res.StatusCode != http.StatusPartialContent && res.StatusCode != http.StatusOK {
			res.Body.Close()
			if res.Header.Get(CorruptHeader) != "" {
				return nil, fmt.Errorf("%s: 조각 %d: %w", urls[shard], shard, ErrCorruptShard)
			}
			return nil, fmt.Errorf("%s: 조각 %d 읽기 %d", urls[shard], shard, res.StatusCode)
		}
		if got := res.Header.Get(ShardIndexHeader); got != strconv.Itoa(shard) {
			res.Body.Close()
			return nil, fmt.Errorf("%s: 조각 %d 를 기대했는데 조각 %q 를 가졌다", urls[shard], shard, got)
		}
		return res.Body, nil
	}
}

// UnreachableError 는 노드에 닿지 못했다는 오류다(연결·이름 풀이 실패, 응답 헤더 전에 끊김). 노드가 HTTP 로 실패를
// 답한 경우(404·503·다른 자리 조각)는 아니다 — 그 노드는 살아 있다. 이것만 배치 서비스에 의심으로 알린다(spec 8.2절).
type UnreachableError struct {
	URL string
	Err error
}

func (e *UnreachableError) Error() string {
	return fmt.Sprintf("%s 에 닿지 못했다: %v", e.URL, e.Err)
}
func (e *UnreachableError) Unwrap() error { return e.Err }

// UnreachableURL 은 err 가 노드에 닿지 못한 것이면 그 주소를 준다.
func UnreachableURL(err error) (string, bool) {
	var u *UnreachableError
	if errors.As(err, &u) {
		return u.URL, true
	}
	return "", false
}

// ParseShards 는 쉼표로 구분한 노드 주소 목록(조각 순서)을 읽는다.
func ParseShards(header string, want int) ([]string, error) {
	var urls []string
	for _, part := range strings.Split(header, ",") {
		if p := strings.TrimSpace(part); p != "" {
			urls = append(urls, p)
		}
	}
	if len(urls) != want {
		return nil, fmt.Errorf("조각 노드 주소가 %d 개여야 한다(받은 것 %d)", want, len(urls))
	}
	return urls, nil
}
