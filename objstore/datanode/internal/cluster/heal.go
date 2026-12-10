package cluster

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/ecio"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
)

// Healer 는 이 노드의 손상 표시된 사본을 같은 그룹의 성한 사본으로 고친다(spec/objstore-design.md 3.5·5.4절).
//
// 손상은 두 곳에서 드러난다 — 읽기 검증(헤더 전에 CRC 를 맞춰 봄)과 스크러버. 둘 다 corrupt_at 을 적고 훅으로 Kick 한다.
// 고치는 방법은 재복제(8.4절)를 그대로 쓴다: 복제면 다른 구성원에서 같은 id 를 받아 CRC 대조 후 저장(1배), 소거 코드면
// 다른 k 조각으로 자기 조각을 재구성(k 배)해 처음 저장할 때의 조각 CRC 와 대조한다. 받은 사본이 손상 행을 바꾼다
// (PutWithID 는 손상 사본을 없는 것으로 친다). 그룹 구성원은 배치 서비스의 클러스터 맵(GET /cluster)에서 읽는다 —
// 노드는 평소 자기 그룹의 다른 구성원을 모른다.
//
// 고치지 못한 사본(다른 사본도 손상, 구성원이 내려감)은 손상 표시가 남아 다음 주기에 다시 시도한다. 그동안에도 그 사본은
// 내주지 않으므로 읽기는 다른 구성원이 맡는다.
type Healer struct {
	store     *store.Store
	syncer    *Syncer
	placement string
	token     string
	self      string
	client    *http.Client
	log       *slog.Logger
	kick      chan struct{}
}

func NewHealer(st *store.Store, syncer *Syncer, placementURL, token, selfURL string, log *slog.Logger) *Healer {
	return &Healer{store: st, syncer: syncer, placement: strings.TrimRight(placementURL, "/"), token: token,
		self: strings.TrimRight(selfURL, "/"), client: &http.Client{Timeout: 5 * time.Second}, log: log,
		kick: make(chan struct{}, 1)}
}

// Kick 은 곧 한 번 돌게 한다(막지 않는다). 저장 엔진의 손상 표시 훅에서 부른다.
func (h *Healer) Kick() {
	select {
	case h.kick <- struct{}{}:
	default:
	}
}

// Run 은 ctx 가 끝날 때까지 Kick 을 받거나 interval 마다 손상 사본을 고친다. 기동 직후에도 한 번 돈다
// (지난 실행에서 고치지 못한 것).
func (h *Healer) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		rep, err := h.HealOnce(ctx)
		switch {
		case err != nil:
			h.log.Warn("손상 사본 수리 실패 — 다음 주기에 다시", "err", err, "healed", rep.Healed, "failed", rep.Failed)
		case rep.Healed > 0 || rep.Failed > 0:
			h.log.Info("손상 사본 수리", "healed", rep.Healed, "failed", rep.Failed, "skipped", rep.Skipped)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-h.kick:
		}
	}
}

// HealReport 는 수리 한 번의 결과다.
type HealReport struct {
	Healed  int `json:"healed"`
	Failed  int `json:"failed"`
	Skipped int `json:"skipped"` // 이 노드가 그 그룹 구성원이 아니거나 자리가 맞지 않음 — 그룹 정리·재복제가 맡는다
}

const healBatch = 100

// HealOnce 는 손상 표시된 사본을 한 번 훑으며 고친다.
func (h *Healer) HealOnce(ctx context.Context) (HealReport, error) {
	var rep HealReport
	corrupt, err := h.store.CorruptBlobs(healBatch)
	if err != nil || len(corrupt) == 0 {
		return rep, err
	}
	groups, err := h.clusterGroups(ctx)
	if err != nil {
		return rep, fmt.Errorf("클러스터 맵: %w", err)
	}
	for _, c := range corrupt {
		g, ok := groups[c.Group]
		pos := -1
		if ok {
			pos = g.position(h.self)
		}
		if pos < 0 {
			rep.Skipped++
			continue
		}
		started := time.Now()
		var st syncStats
		var err error
		if g.Scheme == "ec" {
			err = h.healShard(ctx, g, pos, c, &st)
		} else {
			err = h.healReplica(ctx, g, c, &st)
		}
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		if err != nil {
			rep.Failed++
			h.log.Error("손상 사본을 고치지 못했다", "blob", c.ID.String(), "group", c.Group, "err", err)
			continue
		}
		rep.Healed++
		h.log.Info("손상 사본을 성한 사본으로 고쳤다", "blob", c.ID.String(), "group", c.Group, "scheme", g.Scheme,
			"stored_bytes", st.stored, "fetched_bytes", st.fetched, "took", time.Since(started).Round(time.Millisecond).String())
	}
	return rep, nil
}

// healReplica 는 다른 구성원(동기화됨·살아 있음, 의심받는 노드는 뒤로)에서 같은 id 를 받는다. 출처도 작은 blob 은
// 내주기 전에 검증하므로 손상된 출처는 "손상"으로 답하고 다음 출처로 넘어간다.
func (h *Healer) healReplica(ctx context.Context, g mapGroup, c store.CorruptBlob, st *syncStats) error {
	b := listedBlob{BlobID: c.ID.String(), Size: c.Size, CRC32C: c.CRC32C}
	var errs []string
	for _, m := range g.sources(h.self) {
		before := st.stored
		err := h.syncer.copy(ctx, m.URL, c.Group, c.ID, b, false, st)
		if err == nil && st.stored > before {
			return nil
		}
		if err == nil {
			err = fmt.Errorf("출처에 없다")
		}
		errs = append(errs, fmt.Sprintf("%s: %v", m.NodeID, err))
	}
	return fmt.Errorf("성한 사본을 가진 구성원이 없다: %s", strings.Join(errs, "; "))
}

// healShard 는 다른 k 조각으로 자기 조각을 재구성하고, 처음 저장할 때의 CRC 와 대조해 저장한다.
func (h *Healer) healShard(ctx context.Context, g mapGroup, pos int, c store.CorruptBlob, st *syncStats) error {
	if c.Shard == nil || c.Shard.Index != pos {
		return fmt.Errorf("이 노드의 조각 %+v 가 자리 %d 와 다르다", c.Shard, pos)
	}
	st.unreachable = ecio.Hints{}
	urls := make([]string, len(g.Members))
	for i, m := range g.Members {
		urls[i] = m.URL
		if i != pos && (!m.Up || m.State != "in_sync") {
			st.unreachable[i] = true // 내려갔거나 채우는 중인 조각은 마지막에 시도한다
		}
	}
	logical := c.Shard.LogicalSize
	crc := c.CRC32C
	in := SyncInstruction{Group: c.Group, Scheme: "ec", DataShards: g.DataShards, ParityShards: g.ParityShards,
		Shard: pos, Members: urls}
	return h.syncer.rebuildShard(ctx, in, c.ID, listedBlob{BlobID: c.ID.String(), LogicalSize: &logical}, &crc, st)
}

// mapGroup 은 배치 서비스 클러스터 맵(GET /cluster)의 그룹 중 수리에 필요한 부분이다.
type mapGroup struct {
	ID           uint32      `json:"id"`
	Scheme       string      `json:"scheme"`
	DataShards   int         `json:"data_shards"`
	ParityShards int         `json:"parity_shards"`
	Members      []mapMember `json:"members"`
}

type mapMember struct {
	NodeID  string `json:"node_id"`
	URL     string `json:"url"`
	State   string `json:"state"`
	Up      bool   `json:"up"`
	Suspect bool   `json:"suspect"`
}

// position 은 그룹에서 url 노드의 자리다(복제는 0 이 주 노드, 소거 코드는 조각 번호). 구성원이 아니면 -1.
func (g mapGroup) position(url string) int {
	for i, m := range g.Members {
		if strings.TrimRight(m.URL, "/") == url {
			return i
		}
	}
	return -1
}

// sources 는 self 를 뺀 읽을 수 있는 구성원(동기화됨·살아 있음)이다. 의심받는 노드는 뒤로.
func (g mapGroup) sources(self string) []mapMember {
	var good, suspect []mapMember
	for _, m := range g.Members {
		if strings.TrimRight(m.URL, "/") == self || !m.Up || m.State != "in_sync" {
			continue
		}
		if m.Suspect {
			suspect = append(suspect, m)
		} else {
			good = append(good, m)
		}
	}
	return append(good, suspect...)
}

func (h *Healer) clusterGroups(ctx context.Context) (map[uint32]mapGroup, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.placement+"/cluster", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Objstore-Token", h.token)
	res, err := h.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("배치 서비스 응답 %d", res.StatusCode)
	}
	var body struct {
		Groups []mapGroup `json:"groups"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		return nil, err
	}
	out := make(map[uint32]mapGroup, len(body.Groups))
	for _, g := range body.Groups {
		out[g.ID] = g
	}
	return out, nil
}
