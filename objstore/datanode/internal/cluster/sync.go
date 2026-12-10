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
	"sync"
	"time"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/ecio"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/erasure"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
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
}

func (in SyncInstruction) erasure() bool { return in.Scheme == "ec" }

// Syncer 는 배치 서비스의 지시(재복제·옛 그룹 정리)를 수행한다(spec/objstore-design.md 10.4절).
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
		client: &http.Client{Transport: ecio.NewClusterTransport()}}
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
	if errors.Is(err, context.Canceled) {
		return
	}
	if err != nil {
		j.failed = true
		s.log.Error("재복제 실패 — 다음 하트비트에서 다시 시작한다", "group", group, "source", j.source, "err", err)
		return
	}
	j.done = true
	s.log.Info("재복제 완료", "group", group, "scheme", schemeName(j.in), "source", j.source,
		"blobs_total", stats.copied+stats.skipped,
		"copied", stats.copied, "skipped", stats.skipped,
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
	LogicalSize *int64 `json:"logical_size,omitempty"`
}

type syncStats struct {
	copied, skipped int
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
			if in.erasure() {
				err = s.rebuildShard(ctx, in, id, b, &st)
			} else {
				err = s.copy(ctx, in.Source, in.Group, id, b, &st)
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

// rebuildShard 는 다른 조각 k 개의 같은 구간을 읽어 자기 조각을 계산해 저장한다(spec 10.9·10.11절).
// 조각 하나(S 바이트)를 위해 kS 를 읽는다 — 복제의 재복제(S 를 읽음)보다 4+2 는 네 배, 8+4 는 여덟 배 무겁다.
func (s *Syncer) rebuildShard(ctx context.Context, in SyncInstruction, id store.BlobID, b listedBlob, st *syncStats) error {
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
	fetch := countingFetcher(ecio.RemoteFetcher(s.client, s.token, id.String(), in.Members, -1, nil), &st.fetched,
		st.unreachable)
	rc, err := ecio.Reconstruct(ctx, codec, fetch, st.unreachable, in.Shard, 0, shardSize)
	if err != nil {
		return fmt.Errorf("blob %s 조각 %d 재구성: %w", id, in.Shard, err)
	}
	defer rc.Close()
	if _, err := s.store.PutWithID(in.Group, id, rc, shardSize, nil,
		&store.Shard{Index: in.Shard, LogicalSize: *b.LogicalSize, DataShards: codec.DataShards(),
			ParityShards: codec.ParityShards()}); err != nil {
		return fmt.Errorf("blob %s 조각 저장: %w", id, err)
	}
	st.stored += shardSize
	return nil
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
	res, err := s.do(ctx, http.MethodGet, url)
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

func (s *Syncer) copy(ctx context.Context, source string, group uint32, id store.BlobID, b listedBlob, st *syncStats) error {
	res, err := s.do(ctx, http.MethodGet, source+"/blobs/"+id.String())
	if errors.Is(err, errGone) {
		return nil // 목록을 뽑은 뒤 지워졌다 — 채울 필요가 없다
	}
	if err != nil {
		return err
	}
	defer res.Body.Close()
	crc := b.CRC32C
	if _, err := s.store.PutWithID(group, id, res.Body, b.Size, &crc, nil); err != nil {
		return fmt.Errorf("blob %s 저장: %w", id, err)
	}
	st.stored += b.Size
	st.fetched += b.Size
	return nil
}

var errGone = errors.New("출처에 blob 이 없다")

func (s *Syncer) do(ctx context.Context, method, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Objstore-Token", s.token)
	res, err := s.client.Do(req)
	if err != nil {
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
