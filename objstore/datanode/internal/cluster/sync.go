package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/ecio"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/erasure"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/suspect"
)

// SyncInstruction 은 배치 서비스의 재복제 지시다: Group 의 blob 을 Source(동기화된 구성원)에서 끌어와 채운다.
// 소거 코드 그룹(Scheme "ec")이면 복사가 아니라 재구성이다: 그룹의 부호(DataShards+ParityShards, 없으면 4+2)로
// Members(조각 순서) 중 다른 조각 k 개를 읽어 자기 조각(Shard)을 계산한다.
type SyncInstruction struct {
	Group        uint32   `json:"group"`
	Source       string   `json:"source"`
	Scheme       string   `json:"scheme,omitempty"`
	DataShards   int      `json:"data_shards,omitempty"`
	ParityShards int      `json:"parity_shards,omitempty"`
	Shard        int      `json:"shard,omitempty"`
	Members      []string `json:"members,omitempty"`
	// Move 면 계획된 대체(재균형, spec 9절)다. 그 자리의 옛 구성원(소거 코드면 Members[Shard], 복제면 Source)이
	// 살아 있으므로 소거 코드도 재구성(k 배 읽기)하지 않고 옛 구성원의 조각을 그대로 복사한다(1 배). 옛 구성원에
	// 닿지 못하거나 다른 자리의 조각을 내주면 재구성으로 넘어간다.
	Move bool `json:"move,omitempty"`
	// RateBytesPerSec 는 옮기는 복사의 초당 바이트 상한이다(0 이면 무제한) — 평소 읽기·쓰기를 방해하지 않게
	RateBytesPerSec int64 `json:"rate_bytes_per_sec,omitempty"`
}

func (in SyncInstruction) erasure() bool { return in.Scheme == "ec" }

// Syncer 는 배치 서비스의 지시(재복제·옛 그룹 정리)를 수행한다(spec/objstore-design.md 8.4절).
//
// 재복제는 출처의 그룹 목록을 id 순으로 훑으며, 이미 같은 사본(크기·CRC)이 있는 blob 은 건너뛰고 나머지를 받아
// 같은 id 로 저장한다(CRC 대조). 그래서 중간에 멈춰도 처음부터 다시 돌리면 이어서 채운다.
type Syncer struct {
	store  *store.Store
	token  string
	client *http.Client
	log    *slog.Logger

	mu   sync.Mutex
	jobs map[uint32]*syncJob
	// moveRate 는 옮기는 복사(Move 지시)가 함께 나눠 쓰는 속도 상한이다
	moveRate *throttle
	// stallTimeout 동안 본문이 한 바이트도 오지 않으면 그 요청을 끊는다(기본 10초)
	stallTimeout time.Duration
	// suspect 는 출처·조각 노드에 닿지 못하면 배치 서비스에 알린다(spec 8.2절) — 배치 서비스가 확인해 의심으로 표시하면
	// 다음 하트비트의 지시가 다른 출처로 바뀐다(다운 판정 15초를 기다리지 않는다). nil 이면 알리지 않는다
	suspect *suspect.Reporter
}

// SetSuspectReporter 는 닿지 못한 노드를 배치 서비스에 알리게 한다.
func (s *Syncer) SetSuspectReporter(r *suspect.Reporter) { s.suspect = r }

// 출처가 본문 도중에 죽으면(컨테이너가 사라져 RST 도 오지 않음) 읽기가 TCP 가 포기할 때까지 멈춘다 — E2E 에서
// 옮기던 옛 노드를 죽이자 조각 하나에 30초가 걸렸다. 클러스터 전송은 연결 시간만 묶으므로(큰 본문) 진행이 멈춘 것을 따로 본다.
const defaultStallTimeout = 10 * time.Second

// guardStall 은 parent 에서 나온 ctx 와, 본문을 감싸 읽을 때마다 기한을 미루는 함수를 준다. 기한(stallTimeout)이 지나면
// ctx 가 취소되어 그 ctx 로 연 요청·본문 읽기가 끊긴다. 다 쓰면 stop 을 부른다. node 가 있으면(읽는 노드가 하나) 멈췄을 때
// 그 노드를 배치 서비스에 알린다 — 본문 도중에 죽은 노드다.
func (s *Syncer) guardStall(parent context.Context, node string) (ctx context.Context, wrap func(io.ReadCloser) io.ReadCloser, stop func()) {
	ctx, cancel := context.WithCancel(parent)
	timer := time.AfterFunc(s.stallTimeout, func() {
		cancel()
		s.suspect.Report(node, "재복제 본문이 멈췄다")
	})
	wrap = func(rc io.ReadCloser) io.ReadCloser {
		return &stallReader{ReadCloser: rc, timer: timer, d: s.stallTimeout}
	}
	return ctx, wrap, func() { timer.Stop(); cancel() }
}

type stallReader struct {
	io.ReadCloser
	timer *time.Timer
	d     time.Duration
}

func (r *stallReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if n > 0 {
		r.timer.Reset(r.d)
	}
	return n, err
}

type syncJob struct {
	in     SyncInstruction
	source string
	done   bool
	failed bool
	cancel context.CancelFunc
}

const syncPage = 500

func NewSyncer(st *store.Store, token string, log *slog.Logger) *Syncer {
	return &Syncer{store: st, token: token, log: log, jobs: map[uint32]*syncJob{},
		client: &http.Client{Transport: ecio.NewClusterTransport()}, moveRate: &throttle{},
		stallTimeout: defaultStallTimeout}
}

// Apply 는 하트비트 응답을 반영한다. 지시가 같으면 이어 가고, 출처가 바뀌었거나 실패했으면 다시 시작한다.
// 배치 서비스가 더는 지시하지 않는 그룹(완료가 반영됐거나 다른 노드로 바뀜)의 작업은 정리한다.
func (s *Syncer) Apply(ctx context.Context, reply HeartbeatReply) {
	for _, g := range reply.DropGroups {
		n, err := s.store.DropGroup(g)
		if err != nil {
			s.log.Error("옛 그룹 정리 실패", "group", g, "err", err)
			continue
		}
		s.log.Info("이제 구성원이 아닌 그룹의 사본을 지웠다", "group", g, "blobs", n)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	wanted := map[uint32]bool{}
	for _, in := range reply.Sync {
		wanted[in.Group] = true
		if in.Move {
			s.moveRate.setRate(in.RateBytesPerSec)
		}
		j := s.jobs[in.Group]
		if j != nil && j.source == in.Source && !j.failed {
			continue
		}
		if j != nil {
			j.cancel()
		}
		jobCtx, cancel := context.WithCancel(ctx)
		j = &syncJob{in: in, source: in.Source, cancel: cancel}
		s.jobs[in.Group] = j
		go s.run(jobCtx, in.Group, j)
	}
	for g, j := range s.jobs {
		if !wanted[g] {
			j.cancel()
			delete(s.jobs, g)
		}
	}
}

// SyncedGroups 는 재복제를 다 마친 그룹이다. 하트비트에 실어 알린다.
func (s *Syncer) SyncedGroups() []uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []uint32
	for g, j := range s.jobs {
		if j.done {
			out = append(out, g)
		}
	}
	sort.Slice(out, func(i, k int) bool { return out[i] < out[k] })
	return out
}

func (s *Syncer) run(ctx context.Context, group uint32, j *syncJob) {
	started := time.Now()
	stats, err := s.pull(ctx, j.in)
	s.mu.Lock()
	defer s.mu.Unlock()
	progress := []any{"group", group, "scheme", schemeName(j.in), "source", j.source, "move", j.in.Move,
		"copied", stats.copied, "skipped", stats.skipped, "direct_shards", stats.direct, "rebuilt_shards", stats.rebuilt,
		"stored_bytes", stats.stored, "fetched_bytes", stats.fetched, "took", time.Since(started).Round(time.Millisecond).String()}
	if errors.Is(err, context.Canceled) {
		// 지시가 바뀌었다(출처가 의심받아 다른 구성원으로 바뀌는 등). 받은 것은 남고 다음 작업이 건너뛴다 — 여기까지의 양을 남긴다
		s.log.Info("재복제 중단 — 지시가 바뀌었다", progress...)
		return
	}
	if err != nil {
		j.failed = true
		s.log.Error("재복제 실패 — 다음 하트비트에서 다시 시작한다", append(progress, "err", err)...)
		return
	}
	j.done = true
	s.log.Info("재복제 완료", "group", group, "scheme", schemeName(j.in), "source", j.source, "move", j.in.Move,
		"blobs_total", stats.copied+stats.skipped,
		"copied", stats.copied, "skipped", stats.skipped, "direct_shards", stats.direct, "rebuilt_shards", stats.rebuilt,
		"stored_bytes", stats.stored, "fetched_bytes", stats.fetched, // 복구 비용: 저장한 양 대비 읽어 온 양
		"took", time.Since(started).Round(time.Millisecond).String())
}

func schemeName(in SyncInstruction) string {
	if in.erasure() {
		if in.DataShards == 0 {
			return fmt.Sprintf("ec %d+%d", ecio.DefaultK, ecio.DefaultM)
		}
		return fmt.Sprintf("ec %d+%d", in.DataShards, in.ParityShards)
	}
	return "replica"
}

type listedBlob struct {
	BlobID      string `json:"blob_id"`
	Size        int64  `json:"size"`
	CRC32C      uint32 `json:"crc32c"`
	Shard       *int   `json:"shard,omitempty"`
	LogicalSize *int64 `json:"logical_size,omitempty"`
}

type syncStats struct {
	copied, skipped int
	direct, rebuilt int // 소거 코드: 옛 구성원에서 그대로 복사한 조각 / 재구성한 조각
	stored, fetched int64
	// unreachable 는 이번 재구성에서 닿지 못한 조각 자리다. 다음 blob 부터는 마지막에(한꺼번에) 시도한다 —
	// 함께 내려간 구성원에 blob 마다 연결 제한(2초)을 기다리지 않게(E2E: 4+2 에서 구성원 둘이 내려간 채 재구성하면
	// blob 20개에 30초).
	unreachable ecio.Hints
}

func (s *Syncer) pull(ctx context.Context, in SyncInstruction) (syncStats, error) {
	var st syncStats
	// 목록을 뽑는 순간까지 만들어진 모든 blob(생성 시각 제한 없음)
	until := time.Now().Add(24 * time.Hour).UnixMilli()
	after := ""
	for {
		page, err := s.list(ctx, in.Source, in.Group, after, until)
		if err != nil {
			return st, err
		}
		if len(page) == 0 {
			return st, nil
		}
		for _, b := range page {
			id, err := store.ParseBlobID(b.BlobID)
			if err != nil {
				return st, err
			}
			have, ok, err := s.store.Lookup(id)
			if err != nil {
				return st, err
			}
			if ok && in.erasure() && (have.Shard == nil || have.Shard.Index != in.Shard) {
				// 다른 자리의 조각이다 — 대체로 빠졌던 옛 구성원이 돌아와 같은 그룹의 다른 자리를 맡은 경우(E2E 에서 발견:
				// 옛 조각 0 을 가진 노드가 자리 1 의 대체가 되어 조각 0 을 조각 1 로 내주었다). 지우고 이 자리 조각을 만든다.
				if err := s.store.Delete(id); err != nil {
					return st, err
				}
				ok = false
			}
			if ok && (in.erasure() || s.sameCopy(id, b)) {
				st.skipped++
				continue
			}
			switch {
			case in.erasure() && in.Move:
				err = s.moveShard(ctx, in, id, b, &st)
			case in.erasure():
				err = s.rebuildShard(ctx, in, id, b, nil, &st)
			default:
				err = s.copy(ctx, in.Source, in.Group, id, b, in.Move, &st)
			}
			if err != nil {
				return st, err
			}
			st.copied++
		}
		after = page[len(page)-1].BlobID
	}
}

func (s *Syncer) sameCopy(id store.BlobID, b listedBlob) bool {
	have, ok, err := s.store.Lookup(id)
	return err == nil && ok && have.Size == b.Size && have.CRC32C == b.CRC32C
}

// rebuildShard 는 다른 조각 k 개의 같은 구간을 읽어 자기 조각을 계산해 저장한다(spec 7.1·6.2절).
// 조각 하나(S 바이트)를 위해 kS 를 읽는다 — 복제의 재복제(S 를 읽음)보다 4+2 는 네 배, 8+4 는 여덟 배 무겁다.
// expect 가 있으면 만든 조각의 CRC 를 그 값과 대조한다(손상 수리: 이 노드가 처음 저장할 때의 조각 CRC).
func (s *Syncer) rebuildShard(ctx context.Context, in SyncInstruction, id store.BlobID, b listedBlob, expect *uint32,
	st *syncStats) error {
	if b.LogicalSize == nil {
		return fmt.Errorf("blob %s: 출처 목록에 원래 크기가 없다(소거 코드 조각이 아니다)", id)
	}
	codec, err := ecio.CodecFor(in.DataShards, in.ParityShards)
	if err != nil {
		return err
	}
	if len(in.Members) != codec.TotalShards() || in.Shard < 0 || in.Shard >= codec.TotalShards() {
		return fmt.Errorf("그룹 %d: 부호 %s 에 구성원 %d 개·조각 %d 가 맞지 않다", in.Group, ecio.FormatCode(codec),
			len(in.Members), in.Shard)
	}
	shardSize := erasure.ShardSize(*b.LogicalSize, codec.DataShards())
	if st.unreachable == nil {
		st.unreachable = ecio.Hints{}
	}
	fetch := countingFetcher(s.reporting(ecio.RemoteFetcher(s.client, s.token, id.String(), in.Members, -1, nil)),
		&st.fetched, st.unreachable)
	gctx, guard, stop := s.guardStall(ctx, "") // 조각 k 개를 함께 읽는다 — 어느 것이 멈췄는지 모른다
	defer stop()
	rc, err := ecio.Reconstruct(gctx, codec, fetch, st.unreachable, in.Shard, 0, shardSize)
	if err != nil {
		return fmt.Errorf("blob %s 조각 %d 재구성: %w", id, in.Shard, err)
	}
	rc = guard(rc)
	defer rc.Close()
	if _, err := s.store.PutWithID(in.Group, id, s.limited(ctx, in, rc), shardSize, expect,
		&store.Shard{Index: in.Shard, LogicalSize: *b.LogicalSize, DataShards: codec.DataShards(),
			ParityShards: codec.ParityShards()}); err != nil {
		return fmt.Errorf("blob %s 조각 저장: %w", id, err)
	}
	st.stored += shardSize
	st.rebuilt++
	return nil
}

// moveShard 는 계획된 대체에서 옛 구성원(Members[Shard])의 조각을 그대로 복사한다 — 조각 하나에 그 조각만큼만 읽는다
// (재구성은 k 배). 읽는 쪽은 응답의 조각 번호(X-Objstore-Shard-Index)가 이 자리와 같을 때만 쓰고, 목록을 옛 구성원에서
// 뽑았으면 그 CRC 와도 대조한다(3-4 의 함정 — 다른 자리 조각을 이 자리 조각으로 쓰면 틀린 바이트를 200 으로 준다).
// 옛 구성원에 닿지 못하거나 도중에 끊기거나 번호·CRC 가 다르면 이 blob 은 재구성하고, 닿지 못한 뒤로는 다음 blob 부터
// 바로 재구성한다(blob 마다 연결 제한을 기다리지 않게).
func (s *Syncer) moveShard(ctx context.Context, in SyncInstruction, id store.BlobID, b listedBlob, st *syncStats) error {
	if b.LogicalSize == nil {
		return fmt.Errorf("blob %s: 출처 목록에 원래 크기가 없다(소거 코드 조각이 아니다)", id)
	}
	codec, err := ecio.CodecFor(in.DataShards, in.ParityShards)
	if err != nil {
		return err
	}
	if len(in.Members) != codec.TotalShards() || in.Shard < 0 || in.Shard >= codec.TotalShards() {
		return fmt.Errorf("그룹 %d: 부호 %s 에 구성원 %d 개·조각 %d 가 맞지 않다", in.Group, ecio.FormatCode(codec),
			len(in.Members), in.Shard)
	}
	if st.unreachable == nil {
		st.unreachable = ecio.Hints{}
	}
	if !st.unreachable[in.Shard] {
		shardSize := erasure.ShardSize(*b.LogicalSize, codec.DataShards())
		var crc *uint32
		if strings.TrimRight(in.Source, "/") == strings.TrimRight(in.Members[in.Shard], "/") && b.Shard != nil &&
			*b.Shard == in.Shard {
			c := b.CRC32C // 목록이 옛 구성원의 것이고 그 조각이 이 자리다 — 그 CRC 가 곧 받을 바이트의 CRC
			crc = &c
		}
		fetch := countingFetcher(s.reporting(ecio.RemoteFetcher(s.client, s.token, id.String(), in.Members, -1, nil)),
			&st.fetched, st.unreachable)
		gctx, guard, stop := s.guardStall(ctx, in.Members[in.Shard])
		rc, err := fetch(gctx, in.Shard, 0, shardSize) // 닿지 못하면 countingFetcher 가 그 자리를 닿지 않음으로 적는다
		if err == nil {
			rc = guard(rc)
			_, err = s.store.PutWithID(in.Group, id, s.limited(ctx, in, rc), shardSize, crc,
				&store.Shard{Index: in.Shard, LogicalSize: *b.LogicalSize, DataShards: codec.DataShards(),
					ParityShards: codec.ParityShards()})
			rc.Close()
			if err != nil {
				st.unreachable[in.Shard] = true // 도중에 끊겼거나 멈췄거나 내용이 다르다 — 옛 구성원을 더 믿지 않는다
			}
		}
		stop()
		if err == nil {
			st.stored += shardSize
			st.direct++
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.log.Warn("옛 구성원에서 조각을 복사하지 못해 재구성으로 넘어간다", "group", in.Group, "blob", id.String(),
			"shard", in.Shard, "old_member", in.Members[in.Shard], "err", err)
	}
	return s.rebuildShard(ctx, in, id, b, nil, st)
}

// limited 는 옮기는 복사(Move)면 속도 상한을 건 reader 를 준다.
func (s *Syncer) limited(ctx context.Context, in SyncInstruction, r io.Reader) io.Reader {
	if !in.Move {
		return r
	}
	return &throttledReader{ctx: ctx, r: r, t: s.moveRate}
}

// throttle 은 초당 바이트 상한이다. 읽은 만큼 "다음에 읽어도 되는 시각"을 미루고, 그 시각이 burst 보다 멀면 잔다.
// 여러 작업이 나눠 쓰면 합이 상한을 지킨다.
type throttle struct {
	mu   sync.Mutex
	rate int64
	next time.Time
}

const throttleBurst = 50 * time.Millisecond

func (t *throttle) setRate(rate int64) {
	t.mu.Lock()
	t.rate = rate
	t.mu.Unlock()
}

func (t *throttle) wait(ctx context.Context, n int) error {
	t.mu.Lock()
	if t.rate <= 0 {
		t.mu.Unlock()
		return nil
	}
	now := time.Now()
	if t.next.Before(now) {
		t.next = now
	}
	t.next = t.next.Add(time.Duration(float64(n) / float64(t.rate) * float64(time.Second)))
	d := t.next.Sub(now) - throttleBurst
	t.mu.Unlock()
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type throttledReader struct {
	ctx context.Context
	r   io.Reader
	t   *throttle
}

func (r *throttledReader) Read(p []byte) (int, error) {
	if len(p) > 64<<10 {
		p = p[:64<<10] // 한 번에 크게 읽고 오래 자지 않게
	}
	n, err := r.r.Read(p)
	if n > 0 {
		if werr := r.t.wait(r.ctx, n); werr != nil {
			return n, werr
		}
	}
	return n, err
}

// reporting 은 조각 노드에 닿지 못하면 배치 서비스에 알리는 Fetcher 다.
func (s *Syncer) reporting(f ecio.Fetcher) ecio.Fetcher {
	return func(ctx context.Context, shard int, start, end int64) (io.ReadCloser, error) {
		rc, err := f(ctx, shard, start, end)
		if url, ok := ecio.UnreachableURL(err); ok {
			s.suspect.Report(url, fmt.Sprintf("재복제 조각 %d 읽기", shard))
		}
		return rc, err
	}
}

// countingFetcher 는 읽어 온 바이트를 세고(복구 비용 측정) 닿지 못한 조각 자리를 적는다. 한꺼번에 불릴 수 있다.
func countingFetcher(f ecio.Fetcher, total *int64, unreachable ecio.Hints) ecio.Fetcher {
	var mu sync.Mutex
	return func(ctx context.Context, shard int, start, end int64) (io.ReadCloser, error) {
		rc, err := f(ctx, shard, start, end)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			unreachable[shard] = true
			return nil, err
		}
		delete(unreachable, shard)
		*total += end - start
		return rc, nil
	}
}

func (s *Syncer) list(ctx context.Context, source string, group uint32, after string, until int64) ([]listedBlob, error) {
	url := fmt.Sprintf("%s/blobs?group=%d&after=%s&created_before=%d&limit=%d", source, group, after, until, syncPage)
	res, err := s.do(ctx, source, http.MethodGet, url)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var body struct {
		Blobs []listedBlob `json:"blobs"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("%s 목록 해석: %w", source, err)
	}
	return body.Blobs, nil
}

func (s *Syncer) copy(ctx context.Context, source string, group uint32, id store.BlobID, b listedBlob, move bool,
	st *syncStats) error {
	gctx, guard, stop := s.guardStall(ctx, source)
	defer stop()
	res, err := s.do(gctx, source, http.MethodGet, source+"/blobs/"+id.String())
	if errors.Is(err, errGone) {
		return nil // 목록을 뽑은 뒤 지워졌다 — 채울 필요가 없다
	}
	if err != nil {
		return err
	}
	defer res.Body.Close()
	crc := b.CRC32C
	body := io.Reader(guard(res.Body))
	if move {
		body = &throttledReader{ctx: ctx, r: body, t: s.moveRate}
	}
	if _, err := s.store.PutWithID(group, id, body, b.Size, &crc, nil); err != nil {
		return fmt.Errorf("blob %s 저장: %w", id, err)
	}
	st.stored += b.Size
	st.fetched += b.Size
	return nil
}

var errGone = errors.New("출처에 blob 이 없다")

// do 는 node 에 요청을 보낸다. 닿지 못하면(부른 쪽이 그만둔 것이 아니면) node 를 배치 서비스에 알린다.
func (s *Syncer) do(ctx context.Context, node, method, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Objstore-Token", s.token)
	res, err := s.client.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			s.suspect.Report(node, "재복제 출처 요청")
		}
		return nil, err
	}
	if res.StatusCode == http.StatusNotFound {
		res.Body.Close()
		return nil, errGone
	}
	if res.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 256))
		res.Body.Close()
		return nil, fmt.Errorf("%s %s: %s %s", method, url, strconv.Itoa(res.StatusCode), msg)
	}
	return res, nil
}
