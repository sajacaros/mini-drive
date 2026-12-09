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

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
)

// SyncInstruction 은 배치 서비스의 재복제 지시다: Group 의 blob 을 Source(동기화된 구성원)에서 끌어와 채운다.
type SyncInstruction struct {
	Group  uint32 `json:"group"`
	Source string `json:"source"`
}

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
	source string
	done   bool
	failed bool
	cancel context.CancelFunc
}

const syncPage = 500

func NewSyncer(st *store.Store, token string, log *slog.Logger) *Syncer {
	return &Syncer{store: st, token: token, log: log, jobs: map[uint32]*syncJob{},
		client: &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: time.Minute}}}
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
		j = &syncJob{source: in.Source, cancel: cancel}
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
	copied, skipped, err := s.pull(ctx, group, j.source)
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
	s.log.Info("재복제 완료", "group", group, "source", j.source, "copied", copied, "skipped", skipped,
		"took", time.Since(started).Round(time.Millisecond).String())
}

type listedBlob struct {
	BlobID string `json:"blob_id"`
	Size   int64  `json:"size"`
	CRC32C uint32 `json:"crc32c"`
}

func (s *Syncer) pull(ctx context.Context, group uint32, source string) (copied, skipped int, err error) {
	// 목록을 뽑는 순간까지 만들어진 모든 blob(생성 시각 제한 없음)
	until := time.Now().Add(24 * time.Hour).UnixMilli()
	after := ""
	for {
		page, err := s.list(ctx, source, group, after, until)
		if err != nil {
			return copied, skipped, err
		}
		if len(page) == 0 {
			return copied, skipped, nil
		}
		for _, b := range page {
			id, err := store.ParseBlobID(b.BlobID)
			if err != nil {
				return copied, skipped, err
			}
			if have, ok, err := s.store.Lookup(id); err != nil {
				return copied, skipped, err
			} else if ok && have.Size == b.Size && have.CRC32C == b.CRC32C {
				skipped++
				continue
			}
			if err := s.copy(ctx, source, group, id, b); err != nil {
				return copied, skipped, err
			}
			copied++
		}
		after = page[len(page)-1].BlobID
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

func (s *Syncer) copy(ctx context.Context, source string, group uint32, id store.BlobID, b listedBlob) error {
	res, err := s.do(ctx, http.MethodGet, source+"/blobs/"+id.String())
	if errors.Is(err, errGone) {
		return nil // 목록을 뽑은 뒤 지워졌다 — 채울 필요가 없다
	}
	if err != nil {
		return err
	}
	defer res.Body.Close()
	crc := b.CRC32C
	if _, err := s.store.PutWithID(group, id, res.Body, b.Size, &crc); err != nil {
		return fmt.Errorf("blob %s 저장: %w", id, err)
	}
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
