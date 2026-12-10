package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/ecio"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/erasure"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
)

// ShardsHeader 는 소거 코드 그룹의 구성원 주소를 조각 순서로(쉼표 구분) 싣는다(spec 7.1절).
// 주 노드에 보내는 PUT 이면 그 순서로 조각을 흩고, GET 이면 받은 노드가 조각을 모아(필요하면 복원해) 준다.
// 그룹의 부호는 ecio.CodeHeader("k+m", 없으면 4+2)로 함께 온다(spec 6.2절).
const ShardsHeader = "X-Objstore-Shards"

// UnreachableHeader 는 코디네이터가 조각을 모으며 닿지 못한 노드 주소(쉼표 구분)다. 복원해 200 을 줄 때도 싣는다 —
// API 는 이것을 보고 클러스터 맵을 새로 받아, 다음 요청부터 그 조각을 닿지 않는 조각으로 힌트한다(spec 8.2절).
const UnreachableHeader = "X-Objstore-Unreachable"

// CodeHeader 는 소거 코드 그룹의 부호 "k+m" 이다.
const CodeHeader = ecio.CodeHeader

const encodeWindow = 1 << 20

// erasureIO 는 소거 코드 읽기·쓰기에 쓰는 HTTP 클라이언트다. 부호는 요청마다 CodeHeader 로 받는다.
type erasureIO struct {
	client *http.Client
}

func newErasureIO() *erasureIO {
	return &erasureIO{client: &http.Client{Transport: ecio.NewClusterTransport()}}
}

// requestCodec 은 요청의 부호(CodeHeader)와 조각 노드 목록(ShardsHeader, 조각 k+m 개)을 읽는다.
func requestCodec(r *http.Request, shards string) (*erasure.Codec, []string, error) {
	codec, err := ecio.ParseCode(r.Header.Get(CodeHeader))
	if err != nil {
		return nil, nil, err
	}
	urls, err := ecio.ParseShards(shards, codec.TotalShards())
	if err != nil {
		return nil, nil, fmt.Errorf("부호 %s: %w", ecio.FormatCode(codec), err)
	}
	return codec, urls, nil
}

// putErasure 는 주 노드(조각 0)로서 blob 을 받아 그룹의 부호(k+m)로 인코딩해 k+m 구성원에 흩는다.
// 하나라도 실패하면 다 지우고 502 와 실패한 구성원을 알린다(복제와 같은 규칙).
func (s *Server) putErasure(w http.ResponseWriter, r *http.Request, group uint32, header string) {
	codec, urls, err := requestCodec(r, header)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	spooled, err := s.store.Spool(r.Body, r.ContentLength)
	if !s.storeOK(w, err) {
		return
	}
	defer spooled.Close()

	length := r.ContentLength
	shardSize := erasure.ShardSize(length, codec.DataShards())
	id := store.NewBlobID()
	n := codec.TotalShards()

	writers := make([]*io.PipeWriter, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		pr, pw := io.Pipe()
		writers[i] = pw
		wg.Add(1)
		go func() {
			defer wg.Done()
			shard := &store.Shard{Index: i, LogicalSize: length, DataShards: codec.DataShards(),
				ParityShards: codec.ParityShards()}
			if i == 0 {
				_, errs[i] = s.store.PutWithID(group, id, pr, shardSize, nil, shard)
			} else {
				errs[i] = s.sendShard(r.Context(), urls[i], group, id, shard, shardSize, pr)
			}
			pr.CloseWithError(fmt.Errorf("조각 %d 받는 쪽이 끝났다: %v", i, errs[i])) // 쓰는 쪽이 멈추지 않게
		}()
	}
	feedErr := encodeInto(codec, spooled, length, shardSize, writers)
	wg.Wait()

	// 구성원 하나가 끊겨도 나머지에는 끝까지 보냈으므로 각 구성원의 결과가 그대로 믿을 만하다.
	var failed []string
	for i, err := range errs {
		if err != nil {
			failed = append(failed, urls[i])
		}
	}
	if feedErr != nil || len(failed) > 0 {
		// 모든 구성원에서 지운다(멱등). 성공한 구성원은 응답까지 마쳤으니 저장이 끝나 있어 확실히 지워진다.
		s.store.Delete(id)
		for i := 1; i < n; i++ {
			s.replicator.deleteFrom(urls[i], id)
		}
		s.log.Error("소거 코드 쓰기 실패 — 조각을 지웠다", "blob", id.String(), "failed", failed, "err", feedErr)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]any{"error": fmt.Sprintf("소거 코드 쓰기 실패: %v", feedErr), "failed_replicas": failed})
		return
	}
	writeCreated(w, store.BlobInfo{ID: id, Group: group, Size: length, CRC32C: spooled.CRC})
}

// encodeInto 는 받아 둔 blob 을 window 씩 읽어 데이터 조각 k 개(연속 구간)와 패리티 m 개를 만들어 각 writer 로 흘린다.
// blob 끝을 넘는 자리는 0 으로 채운다.
//
// 받는 쪽 하나가 끊겨도 나머지에는 끝까지 보낸다. 중간에 모두 끊으면, 이미 조각을 다 받은 구성원이 저장을
// 마치기 전에 정리(DELETE)가 먼저 도착해 조각이 남는 경합이 생긴다(테스트로 확인). 원본을 못 읽으면 모두 끊는다.
func encodeInto(codec *erasure.Codec, src io.ReaderAt, length, shardSize int64, writers []*io.PipeWriter) error {
	k, n := codec.DataShards(), codec.TotalShards()
	broken := make([]bool, n)
	data := make([][]byte, k)
	parity := make([][]byte, n-k)
	for p := int64(0); p < shardSize; p += encodeWindow {
		w := min(int64(encodeWindow), shardSize-p)
		for i := 0; i < k; i++ {
			data[i] = make([]byte, w)
			at := int64(i)*shardSize + p
			if avail := length - at; avail > 0 {
				if _, err := src.ReadAt(data[i][:min(w, avail)], at); err != nil && err != io.EOF {
					for _, wr := range writers {
						wr.CloseWithError(err)
					}
					return err
				}
			}
		}
		for j := range parity {
			parity[j] = make([]byte, w)
		}
		codec.Encode(data, parity)
		for i, buf := range append(append([][]byte{}, data...), parity...) {
			if !broken[i] {
				if _, err := writers[i].Write(buf); err != nil {
					broken[i] = true // 받는 쪽이 끝났다. 그 결과(오류)는 errs 에 남는다
				}
			}
		}
	}
	for _, wr := range writers {
		wr.Close()
	}
	return nil
}

func (s *Server) sendShard(ctx context.Context, base string, group uint32, id store.BlobID, shard *store.Shard,
	size int64, body io.Reader) error {
	url := fmt.Sprintf("%s/blobs/%s?group=%d&shard=%d&logical_size=%d&k=%d&m=%d", strings.TrimRight(base, "/"), id,
		group, shard.Index, shard.LogicalSize, shard.DataShards, shard.ParityShards)
	if size == 0 {
		// 길이 0 에 본문이 nil 이 아니면 net/http 는 길이를 모르는 것으로 보고 chunked 로 보낸다(데이터 노드는 411)
		body = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, body)
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set(TokenHeader, s.token)
	res, err := s.ec.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 256))
		return fmt.Errorf("%s: 조각 저장 %d %s", base, res.StatusCode, msg)
	}
	return nil
}

// getErasure 는 이 노드가 가진 조각의 blob 을 원래 바이트로 돌려준다(코디네이터). 요청 범위에 걸친 데이터 조각을
// 차례로 읽고, 조각 주인에게 닿지 못하면 다른 조각들로 복원한다.
func (s *Server) getErasure(w http.ResponseWriter, r *http.Request, b *store.Blob) {
	codec, urls, err := requestCodec(r, r.Header.Get(ShardsHeader))
	if err != nil {
		b.Close()
		writeError(w, http.StatusBadRequest, "소거 코드 blob 은 "+ShardsHeader+" 가 필요하다: "+err.Error())
		return
	}
	id, self, length := b.ID, b.Shard.Index, b.Shard.LogicalSize
	b.Close() // 메타데이터만 필요했다. 조각은 Fetcher 가 필요할 때 연다
	shardSize := erasure.ShardSize(length, codec.DataShards())

	start, end, partial, err := parseRange(r.Header.Get("Range"), length)
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Accept-Ranges", "bytes")
	if err != nil {
		h.Set("Content-Range", fmt.Sprintf("bytes */%d", length))
		writeError(w, http.StatusRequestedRangeNotSatisfiable, err.Error())
		return
	}

	// 필요한 조각을 헤더를 보내기 전에 모두 연다. 복원조차 안 되면(조각 m+1 개 이상 손실) 여기서 503 으로 깔끔히 답해
	// API 가 다른 구성원으로 넘어가게 한다 — 200 을 보낸 뒤 끊으면 받는 쪽이 남은 바이트를 기다리며 멈춘다(E2E 에서 확인).
	var readers []io.ReadCloser
	hints := ecio.ParseHints(r.Header.Get(ecio.UnavailableHeader))
	var unreachable unreachableSet
	if r.Method != http.MethodHead {
		fetch := s.reportingFetcher(ecio.RemoteFetcher(s.ec.client, s.token, id.String(), urls, self, s.localShard(id)),
			&unreachable)
		for i := 0; i < codec.DataShards(); i++ {
			lo := int64(i) * shardSize
			hi := min(lo+shardSize, length)
			a, z := max(start, lo), min(end, hi)
			if a >= z {
				continue
			}
			rc, err := ecio.ReadShard(r.Context(), codec, fetch, hints, i, a-lo, z-lo)
			// 이번 요청에서 닿지 못한 조각은 다음 조각을 읽을 때 힌트로 넘긴다 — 같은 노드에 조각마다 연결 제한(2초)을
			// 다시 기다리지 않게(E2E: 8+4 에서 조각 넷을 잃자 첫 요청이 42초). 요청 하나 안에서만 기억한다
			unreachable.addShardsTo(hints)
			if err != nil {
				for _, opened := range readers {
					opened.Close()
				}
				unreachable.setHeader(h)
				s.log.Error("소거 코드 읽기 실패", "blob", id.String(), "shard", i, "err", err)
				writeError(w, http.StatusServiceUnavailable, "조각을 모을 수 없다: "+err.Error())
				return
			}
			readers = append(readers, rc)
		}
	}

	unreachable.setHeader(h)
	h.Set("Content-Length", strconv.FormatInt(end-start, 10))
	status := http.StatusOK
	if partial {
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end-1, length))
		status = http.StatusPartialContent
	}
	w.WriteHeader(status)
	defer func() {
		for _, rc := range readers {
			rc.Close()
		}
	}()
	for _, rc := range readers {
		if _, err := io.Copy(w, rc); err != nil {
			s.log.Error("소거 코드 읽기 중 끊김", "blob", id.String(), "err", err)
			panic(http.ErrAbortHandler) // 헤더가 나갔다 — 연결을 끊어 잘린 응답임을 알린다
		}
	}
}

// unreachableSet 은 한 요청에서 닿지 못한 노드 주소다. 복원의 힌트 조각은 한꺼번에 열리므로 잠근다.
type unreachableSet struct {
	mu     sync.Mutex
	urls   []string
	shards []int
}

func (u *unreachableSet) add(url string, shard int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.shards = append(u.shards, shard)
	for _, have := range u.urls {
		if have == url {
			return
		}
	}
	u.urls = append(u.urls, url)
}

// addShardsTo 는 닿지 못한 조각 번호를 힌트에 더한다.
func (u *unreachableSet) addShardsTo(h ecio.Hints) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, i := range u.shards {
		h[i] = true
	}
}

func (u *unreachableSet) setHeader(h http.Header) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.urls) > 0 {
		h.Set(UnreachableHeader, strings.Join(u.urls, ","))
	}
}

// reportingFetcher 는 조각 노드에 닿지 못하면 그 주소를 적고 배치 서비스에 알린다(비동기). 복원에 성공해도 알린다 —
// 이 요청은 버텼지만 다음 요청들이 같은 노드에 연결 제한을 기다리지 않게 하려는 것이다.
func (s *Server) reportingFetcher(f ecio.Fetcher, set *unreachableSet) ecio.Fetcher {
	return func(ctx context.Context, shard int, start, end int64) (io.ReadCloser, error) {
		rc, err := f(ctx, shard, start, end)
		if url, ok := ecio.UnreachableURL(err); ok {
			set.add(url, shard)
			s.suspect.Report(url, fmt.Sprintf("조각 %d 읽기", shard))
		}
		return rc, err
	}
}

// localShard 는 이 노드가 가진 조각을 여는 Fetcher 다. 가진 조각이 기대한 번호가 아니면 쓰지 않는다.
func (s *Server) localShard(id store.BlobID) ecio.Fetcher {
	return func(ctx context.Context, shard int, start, end int64) (io.ReadCloser, error) {
		b, err := s.store.Get(id)
		if err != nil {
			return nil, err
		}
		if b.Shard == nil || b.Shard.Index != shard {
			b.Close()
			return nil, fmt.Errorf("조각 %d 를 기대했는데 이 노드의 조각은 %+v 다", shard, b.Shard)
		}
		if b.Verifiable() {
			// 원격 조각과 같은 규칙: 통째로 검증한 뒤 잘라 준다. 손상이면 오류 — ReadShard·Reconstruct 가 닿지 않는 조각처럼
			// 건너뛰고 다른 k 조각으로 복원한다(교재 그림 19: 다르면 다른 장애 도메인에서 다시 읽는다)
			data, err := b.ReadVerified(start, end)
			b.Close()
			if errors.Is(err, store.ErrChecksum) {
				s.log.Error("이 노드의 조각이 손상됐다 — 다른 조각으로 복원한다", "blob", id.String(), "shard", shard)
				return nil, fmt.Errorf("조각 %d: %w", shard, ecio.ErrCorruptShard)
			}
			if err != nil {
				return nil, err
			}
			return io.NopCloser(bytes.NewReader(data)), nil
		}
		return readCloser{Reader: b.Range(start, end), close: b.Close}, nil
	}
}

type readCloser struct {
	io.Reader
	close func()
}

func (r readCloser) Close() error {
	r.close()
	return nil
}

// parseShard 는 조각 사본 PUT 의 ?shard=&logical_size=&k=&m= 를 읽는다. 없으면 통째 blob(nil).
// k·m(부호)은 3-5 부터 싣는다. 없으면 0(모름) — 부호를 싣지 않는 옛 주 노드와도 섞여 돌 수 있게.
func parseShard(r *http.Request) (*store.Shard, error) {
	q := r.URL.Query()
	if q.Get("shard") == "" {
		return nil, nil
	}
	index, err1 := strconv.Atoi(q.Get("shard"))
	logical, err2 := strconv.ParseInt(q.Get("logical_size"), 10, 64)
	if err1 != nil || err2 != nil || index < 0 || logical < 0 {
		return nil, fmt.Errorf("shard·logical_size 가 올바르지 않다")
	}
	sh := &store.Shard{Index: index, LogicalSize: logical}
	if q.Get("k") != "" || q.Get("m") != "" {
		k, err1 := strconv.Atoi(q.Get("k"))
		m, err2 := strconv.Atoi(q.Get("m"))
		if err1 != nil || err2 != nil || k < 0 || m < 0 || k+m > 255 || (k == 0) != (m == 0) || (k > 0 && index >= k+m) {
			return nil, fmt.Errorf("k·m 이 올바르지 않다")
		}
		sh.DataShards, sh.ParityShards = k, m
	}
	if index > 255 {
		return nil, fmt.Errorf("shard 가 너무 크다")
	}
	return sh, nil
}
