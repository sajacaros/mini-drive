// Package cluster 는 데이터 노드가 배치 서비스(placement)와 나누는 일이다(spec/objstore-design.md 8.4절).
package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"syscall"
	"time"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
)

// Identity 는 배치 서비스에 알리는 이 노드의 정체다.
// DC·Host 는 가상 클러스터 맵(교재 그림 9: Root → DC → Host → Partition)의 위치다. 배치 서비스는 한 그룹의 구성원을
// 서로 다른 호스트에, 한 DC 에 DC 상한 넘게 두지 않는다(spec 6.5절).
type Identity struct {
	ID   string // 재기동해도 같아야 한다(DATANODE_ID)
	URL  string // 다른 노드·API 가 이 노드에 닿는 주소
	DC   string // 데이터 센터(DATANODE_DC)
	Host string // 호스트(DATANODE_HOST, 기본은 노드 id — 컨테이너 하나 = 노드 하나 = 호스트 하나)
}

// Heartbeat 는 배치 서비스에 보내는 상태 보고다.
type Heartbeat struct {
	ID            string             `json:"id"`
	URL           string             `json:"url"`
	DC            string             `json:"dc"`
	Host          string             `json:"host"`
	CapacityBytes uint64             `json:"capacity_bytes"`
	FreeBytes     uint64             `json:"free_bytes"`
	Groups        map[string]int     `json:"groups"`        // 그룹 id → 살아 있는 blob 수
	SyncedGroups  []uint32           `json:"synced_groups"` // 재복제를 다 마친 그룹
	Volumes       []store.VolumeInfo `json:"volumes"`       // 볼륨 파일들(맵에 보여 주기만 한다 — 배치는 이 층을 보지 않는다)
}

// HeartbeatReply 는 배치 서비스의 지시다. DropGroups 는 이 노드가 더는 구성원이 아닌 그룹, Sync 는 채울 그룹.
type HeartbeatReply struct {
	DropGroups []uint32          `json:"drop_groups"`
	Sync       []SyncInstruction `json:"sync"`
}

// Reporter 는 주기적으로 하트비트를 보낸다.
type Reporter struct {
	identity  Identity
	placement string
	token     string
	dataDir   string
	store     *store.Store
	client    *http.Client
	log       *slog.Logger
	syncer    *Syncer
}

func NewReporter(identity Identity, placementURL, token, dataDir string, st *store.Store, log *slog.Logger,
	syncer *Syncer) *Reporter {
	return &Reporter{identity: identity, placement: placementURL, token: token, dataDir: dataDir, store: st,
		client: &http.Client{Timeout: 5 * time.Second}, log: log, syncer: syncer}
}

// Run 은 ctx 가 끝날 때까지 interval 마다 하트비트를 보낸다. 첫 하트비트는 바로 보낸다.
func (r *Reporter) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := r.beat(ctx); err != nil {
			r.log.Warn("하트비트 실패", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *Reporter) beat(ctx context.Context) error {
	hb, err := r.snapshot()
	if err != nil {
		return err
	}
	body, _ := json.Marshal(hb)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.placement+"/heartbeat", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Objstore-Token", r.token)
	res, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("배치 서비스 응답 %d", res.StatusCode)
	}
	var reply HeartbeatReply
	if err := json.NewDecoder(res.Body).Decode(&reply); err != nil {
		return err
	}
	if r.syncer != nil {
		r.syncer.Apply(ctx, reply)
	}
	return nil
}

func (r *Reporter) snapshot() (Heartbeat, error) {
	counts, err := r.store.GroupCounts()
	if err != nil {
		return Heartbeat{}, err
	}
	groups := make(map[string]int, len(counts))
	for g, n := range counts {
		groups[strconv.FormatUint(uint64(g), 10)] = n
	}
	volumes, err := r.store.Volumes()
	if err != nil {
		return Heartbeat{}, err
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(r.dataDir, &fs); err != nil {
		return Heartbeat{}, err
	}
	hb := Heartbeat{
		ID: r.identity.ID, URL: r.identity.URL, DC: r.identity.DC, Host: r.identity.Host,
		CapacityBytes: fs.Blocks * uint64(fs.Bsize),
		FreeBytes:     fs.Bavail * uint64(fs.Bsize),
		Groups:        groups,
		SyncedGroups:  []uint32{},
		Volumes:       volumes,
	}
	if r.syncer != nil {
		hb.SyncedGroups = r.syncer.SyncedGroups()
	}
	return hb, nil
}
