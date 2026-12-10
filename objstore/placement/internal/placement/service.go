// Package placement 는 배치 서비스다(spec/objstore-design.md 6절, 교재 9장 "배치 서비스").
//
// 데이터 노드의 하트비트로 가상 클러스터 맵(교재 그림 9: Root → DC → Host → Partition, spec 6.5절)을 유지하고,
// 한 DC 에 몰리지 않게(DC 상한) 서로 다른 호스트의 노드를 묶어 그룹을 만들고, 쓰기마다 쓸 수 있는 그룹을 정해 준다.
// 상태는 자체 SQLite 에 둔다.
package placement

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// 그룹 구성원의 상태.
const (
	InSync  = "in_sync" // 그룹의 모든 blob 을 갖고 있다 — 읽기·쓰기 대상
	Syncing = "syncing" // 복구로 채우는 중 — 아직 읽기 대상이 아니다(3-2)
)

var ErrNoWritableGroup = errors.New("쓸 수 있는 복제 그룹이 없다")

// Config 는 배치 정책이다.
type Config struct {
	Replicas      int // 복제 그룹 크기(복제 수). 기본 3
	DesiredGroups int // 유지할 복제 그룹 수. 기본 3
	// ECProfiles 는 유지할 소거 코드 그룹을 부호별로 적는다(예: 4+2 하나, 8+4 하나). 비면 소거 코드를 쓰지 않는다.
	// 그룹 크기는 k+m 이다. spec 7.1·6.2절
	ECProfiles []ECProfile
	// ECMinSize 이상인 blob 은 쓸 수 있는 소거 코드 그룹이 있으면 그리로 보낸다. 작은 blob 은 복제가 낫다
	// (조각 k+m 개의 헤더·요청 비용, 작은 Range 읽기도 조각 주인을 거쳐야 한다). 기본 1 MiB
	ECMinSize int64
	// ECWideMinSize 이상인 blob 은 가장 넓은 부호(예: 8+4)를, 그보다 작은 소거 코드 blob 은 가장 좁은 부호(4+2)를
	// 먼저 고른다 — 넓은 부호는 조각이 작아지므로 큰 blob 에만 쓴다. 기본 4 MiB
	ECWideMinSize int64
	NodeTimeout   time.Duration // 하트비트가 이만큼 없으면 다운. 기본 15s(교재의 예)
	// StartupGrace 동안은 새 그룹을 만들지 않는다 — 기존 노드가 자기 그룹을 먼저 알릴 시간을 준다.
	StartupGrace time.Duration
	// ReplaceAfter 넘게 다운인 구성원은 다른 노드로 대체하고 재복제한다. 기본 5m — 배포·재기동처럼 잠깐
	// 내려간 노드 때문에 그룹 전체를 다시 복제하지 않으려고 다운 판정(NodeTimeout)보다 길게 둔다.
	ReplaceAfter time.Duration
	// Rebalance 가 켜져 있으면 쏠린 그룹의 구성원을 덜 쓰인 노드로 옮긴다(계획된 대체, spec 9절).
	Rebalance bool
	// RebalanceInterval 마다 한 번 옮길 것을 찾는다. 기본 30s
	RebalanceInterval time.Duration
	// RebalanceDrain 은 옮기기를 정한 뒤 복사를 시작하기까지 기다리는 시간이다 — 그 그룹은 쓰기 배정에서 빠지지만
	// 이미 배정받아 진행 중인 쓰기가 끝나야 새 구성원의 목록에 들어간다. 기본 30s
	RebalanceDrain time.Duration
	// RebalanceRate 는 옮기는 복사의 초당 바이트 상한이다(데이터 노드가 지킨다). 0 이면 기본 32 MiB/s, 음수면 무제한
	RebalanceRate int64
	// ProbeTimeout 은 의심 보고를 받았을 때 배치 서비스가 그 노드의 /health 를 직접 찔러 보는 제한 시간이다(spec 8.2절).
	// 기본 1s — 데이터 경로의 연결 제한(2초)보다 짧게.
	ProbeTimeout time.Duration
	// Probe 는 확인 탐침이다: 닿으면 nil. 비우면 url+"/health" GET 이 200 인지 본다(테스트에서 바꾼다).
	Probe func(ctx context.Context, url string) error
	// WriteCooldown 은 쓰기 실패 보고에 그룹이 실려 오면 그 그룹을 쓰기 배정에서 빼 두는 시간이다(spec 8.3절).
	// 노드 의심(탐침을 거침)과 별개다 — 주·부 노드 사이만 끊겨 탐침은 성공해도 그 그룹의 쓰기는 실패하므로. 기본 5s
	WriteCooldown time.Duration
	Now           func() time.Time
	Log           *slog.Logger
}

func (c *Config) fill() {
	if c.Replicas <= 0 {
		c.Replicas = 3
	}
	if c.DesiredGroups <= 0 {
		c.DesiredGroups = 3
	}
	if c.ECMinSize <= 0 {
		c.ECMinSize = 1 << 20
	}
	if c.ECWideMinSize <= 0 {
		c.ECWideMinSize = 4 << 20
	}
	// 좁은 부호부터(조각 수, 그다음 데이터 조각 수 순). 배정 선호 순서가 이 순서를 따른다
	c.ECProfiles = append([]ECProfile{}, c.ECProfiles...)
	sort.SliceStable(c.ECProfiles, func(i, j int) bool { return c.ECProfiles[i].Code.less(c.ECProfiles[j].Code) })
	if c.NodeTimeout <= 0 {
		c.NodeTimeout = 15 * time.Second
	}
	if c.ReplaceAfter <= 0 {
		c.ReplaceAfter = 5 * time.Minute
	}
	if c.RebalanceInterval <= 0 {
		c.RebalanceInterval = 30 * time.Second
	}
	if c.RebalanceDrain <= 0 {
		c.RebalanceDrain = 30 * time.Second
	}
	if c.RebalanceRate == 0 {
		c.RebalanceRate = 32 << 20
	}
	if c.ProbeTimeout <= 0 {
		c.ProbeTimeout = time.Second
	}
	if c.WriteCooldown <= 0 {
		c.WriteCooldown = 5 * time.Second
	}
	if c.Probe == nil {
		c.Probe = healthProbe
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Log == nil {
		c.Log = slog.New(slog.DiscardHandler)
	}
}

// Node 는 클러스터 맵의 데이터 노드다.
type Node struct {
	ID  string
	URL string
	// DC·Host 는 클러스터 맵의 위치다(spec 6.5절). 그룹의 구성원은 호스트가 모두 다르고, 한 DC 에 DC 상한(dcCap)
	// 넘게 들지 않는다. 지금은 컨테이너 하나 = 데이터 노드 하나 = 호스트 하나라 Host 의 기본값은 노드 id 다.
	DC            string
	Host          string
	CapacityBytes uint64
	FreeBytes     uint64
	LastSeen      time.Time
	// UpSince 는 이번에 살아난(처음 붙었거나 다운에서 돌아온) 하트비트 시각이다. 메모리만 — 대체 후보의 안정 조건에 쓴다
	UpSince time.Time
	Groups  map[uint32]int // 그룹 id → 노드가 가진 blob 수(하트비트 보고)
	// Volumes 는 노드 안의 볼륨 파일(교재 그림 9 의 Partition)이다. 하트비트마다 바뀌어 저장하지 않는다 — 맵에 보여 주기만
	// 하고 배치는 이 층을 보지 않는다(Ceph CRUSH 처럼 장애 도메인은 호스트, 디스크는 잎).
	Volumes []VolumeView
	// SuspectedAt 은 데이터 경로(API·데이터 노드)가 이 노드에 닿지 못했다고 알리고 배치 서비스도 닿지 못함을 확인한
	// 시각이다(spec 8.2절). 그 뒤 하트비트가 오기 전까지는 쓰기 배정에서 빼고, 클러스터 맵에 suspect 로 실어 읽기에서
	// 뒤로 미룬다 — 하트비트 시간 초과(다운 판정)를 기다리지 않으려고. 대체(재복제)의 판단에는 쓰지 않는다. 저장하지 않는다.
	SuspectedAt time.Time
}

// Member 는 그룹 구성원이다. 순서가 의미 있다 — 0번이 주 노드.
type Member struct {
	NodeID string
	State  string
}

// 그룹의 보호 방식.
const (
	SchemeReplica = "replica" // 3중 복제
	SchemeEC      = "ec"      // 리드-솔로몬 k+m(그룹마다 Code)
)

// Code 는 소거 코드 부호다: 데이터 조각 K 개 + 패리티 조각 M 개. 그룹 크기는 K+M 이고 아무 M 조각을 잃어도 복원된다.
type Code struct {
	K, M int
}

// DefaultCode 는 부호를 적지 않은 소거 코드 그룹(3-3 에 만든 그룹)의 부호다.
var DefaultCode = Code{K: 4, M: 2}

func (c Code) String() string { return fmt.Sprintf("%d+%d", c.K, c.M) }

func (c Code) less(o Code) bool {
	if c.K+c.M != o.K+o.M {
		return c.K+c.M < o.K+o.M
	}
	return c.K < o.K
}

// ECProfile 은 유지할 소거 코드 그룹 수를 부호별로 적은 것이다.
type ECProfile struct {
	Code   Code
	Groups int
}

// ParseECProfiles 는 "4+2:1,8+4:1" 꼴(부호:그룹 수, 쉼표 구분)을 읽는다. 빈 문자열이면 소거 코드를 쓰지 않는다.
func ParseECProfiles(raw string) ([]ECProfile, error) {
	var out []ECProfile
	seen := map[Code]bool{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		codePart, countPart, ok := strings.Cut(part, ":")
		if !ok {
			countPart = "1"
		}
		code, err := ParseCode(codePart)
		if err != nil {
			return nil, err
		}
		groups, err := strconv.Atoi(strings.TrimSpace(countPart))
		if err != nil || groups < 0 {
			return nil, fmt.Errorf("%q: 그룹 수가 올바르지 않다", part)
		}
		if seen[code] {
			return nil, fmt.Errorf("부호 %s 가 두 번 나왔다", code)
		}
		seen[code] = true
		out = append(out, ECProfile{Code: code, Groups: groups})
	}
	return out, nil
}

// ParseCode 는 "8+4" 를 읽는다. 조각 수는 GF(2⁸) 부호의 한계(256)보다 훨씬 작게 묶는다 — 그룹 하나가 노드 k+m 개다.
func ParseCode(raw string) (Code, error) {
	ks, ms, ok := strings.Cut(strings.TrimSpace(raw), "+")
	k, err1 := strconv.Atoi(strings.TrimSpace(ks))
	m, err2 := strconv.Atoi(strings.TrimSpace(ms))
	if !ok || err1 != nil || err2 != nil || k < 1 || m < 1 || k+m > 32 {
		return Code{}, fmt.Errorf("부호 %q 가 올바르지 않다(k+m, 1 ≤ k·m, k+m ≤ 32)", raw)
	}
	return Code{K: k, M: m}, nil
}

type Group struct {
	ID     uint32
	Scheme string
	// Code 는 소거 코드 그룹의 부호다. 복제 그룹이면 0 값이다.
	Code      Code
	Members   []Member
	CreatedAt time.Time
	// Move 는 진행 중인 계획된 대체(재균형)다. 없으면 nil
	Move *Move
}

// Service 는 배치 서비스의 상태와 결정이다. 메서드는 동시에 불러도 된다.
type Service struct {
	cfg     Config
	db      *sql.DB
	started time.Time

	mu     sync.Mutex
	nodes  map[string]*Node
	groups map[uint32]*Group
	nextRR int // 쓰기 그룹 배정 순번(round-robin)
	// formerMembers 는 대체된 옛 구성원이다. 돌아오면 그 그룹을 지우게 한다.
	formerMembers map[uint32]map[string]bool
	// blockedRepair 는 대체 후보가 없어 경고를 남긴 자리다("그룹/자리/노드"). 같은 경고를 조정마다 되풀이하지 않으려고. 메모리만
	blockedRepair map[string]bool
	// lastRebalance 는 마지막으로 옮길 것을 찾은 시각이다(RebalanceInterval).
	lastRebalance time.Time
	// probes 는 진행 중인 확인 탐침이다(노드 id → 탐침). 같은 노드에 대한 보고는 하나의 탐침을 함께 기다린다.
	probes map[string]*probeCall
	// cooling 은 쓰기 실패로 쉬는 그룹이다(그룹 id → 쉼이 끝나는 시각). 메모리에만 둔다
	cooling map[uint32]time.Time
}

func Open(path string, cfg Config) (*Service, error) {
	cfg.fill()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`
CREATE TABLE IF NOT EXISTS nodes (
  id TEXT PRIMARY KEY, url TEXT NOT NULL, dc TEXT NOT NULL DEFAULT '', host TEXT NOT NULL DEFAULT '',
  capacity INTEGER NOT NULL, free INTEGER NOT NULL, last_seen INTEGER NOT NULL, groups_json TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS groups (id INTEGER PRIMARY KEY, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS members (
  group_id INTEGER NOT NULL, position INTEGER NOT NULL, node_id TEXT NOT NULL, state TEXT NOT NULL,
  PRIMARY KEY (group_id, position));
CREATE TABLE IF NOT EXISTS former_members (group_id INTEGER NOT NULL, node_id TEXT NOT NULL,
  PRIMARY KEY (group_id, node_id));
CREATE TABLE IF NOT EXISTS moves (group_id INTEGER PRIMARY KEY, position INTEGER NOT NULL,
  from_node TEXT NOT NULL, to_node TEXT NOT NULL, started_at INTEGER NOT NULL);`); err != nil {
		db.Close()
		return nil, err
	}
	// 3-3 전에 만든 placement.db 에는 scheme 열이 없다 — 있던 그룹은 모두 복제 그룹이다.
	// 3-4 전에 만든 placement.db 에는 부호 열이 없다 — 있던 소거 코드 그룹은 모두 4+2 다(복제 그룹은 읽을 때 무시).
	for _, col := range [][2]string{
		{"scheme", `TEXT NOT NULL DEFAULT 'replica'`},
		{"data_shards", `INTEGER NOT NULL DEFAULT 4`},
		{"parity_shards", `INTEGER NOT NULL DEFAULT 2`},
	} {
		if err := addColumnIfMissing(db, "groups", col[0], col[1]); err != nil {
			db.Close()
			return nil, err
		}
	}
	if err := migrateNodeZone(db); err != nil {
		db.Close()
		return nil, err
	}
	s := &Service{cfg: cfg, db: db, started: cfg.Now(), nodes: map[string]*Node{}, groups: map[uint32]*Group{},
		formerMembers: map[uint32]map[string]bool{}, blockedRepair: map[string]bool{}, probes: map[string]*probeCall{},
		cooling: map[uint32]time.Time{}}
	if err := s.load(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Service) Close() error { return s.db.Close() }

func (s *Service) load() error {
	rows, err := s.db.Query(`SELECT id, url, dc, host, capacity, free, last_seen, groups_json FROM nodes`)
	if err != nil {
		return err
	}
	for rows.Next() {
		n := &Node{}
		var lastSeen int64
		var groupsJSON string
		if err := rows.Scan(&n.ID, &n.URL, &n.DC, &n.Host, &n.CapacityBytes, &n.FreeBytes, &lastSeen, &groupsJSON); err != nil {
			rows.Close()
			return err
		}
		n.LastSeen = time.UnixMilli(lastSeen)
		n.DC, n.Host = dcName(n.DC), hostName(n.Host, n.ID)
		n.Groups = decodeGroupCounts(groupsJSON)
		s.nodes[n.ID] = n
	}
	rows.Close()
	rows, err = s.db.Query(`SELECT group_id, node_id FROM former_members`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var g uint32
		var node string
		if err := rows.Scan(&g, &node); err != nil {
			rows.Close()
			return err
		}
		if s.formerMembers[g] == nil {
			s.formerMembers[g] = map[string]bool{}
		}
		s.formerMembers[g][node] = true
	}
	rows.Close()
	rows, err = s.db.Query(`SELECT g.id, g.scheme, g.data_shards, g.parity_shards, g.created_at, m.node_id, m.state
		FROM groups g JOIN members m ON m.group_id = g.id ORDER BY g.id, m.position`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id uint32
		var scheme string
		var code Code
		var created int64
		var m Member
		if err := rows.Scan(&id, &scheme, &code.K, &code.M, &created, &m.NodeID, &m.State); err != nil {
			rows.Close()
			return err
		}
		g := s.groups[id]
		if g == nil {
			g = &Group{ID: id, Scheme: scheme, CreatedAt: time.UnixMilli(created)}
			if scheme == SchemeEC {
				g.Code = code
			}
			s.groups[id] = g
		}
		g.Members = append(g.Members, m)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	return s.loadMoves()
}

// HeartbeatReport 는 데이터 노드가 보낸 상태다.
type HeartbeatReport struct {
	ID            string
	URL           string
	DC            string // 비면 "default"
	Host          string // 비면 노드 id
	CapacityBytes uint64
	FreeBytes     uint64
	Groups        map[uint32]int
	SyncedGroups  []uint32 // 재복제를 다 마친 그룹
	Volumes       []VolumeView
}

// Heartbeat 는 노드 상태를 갱신하고 클러스터 맵을 맞춘 뒤, 그 노드가 할 일(재복제·옛 그룹 정리)을 돌려준다.
func (s *Service) Heartbeat(hb HeartbeatReport) (HeartbeatReply, error) {
	if hb.ID == "" || hb.URL == "" {
		return HeartbeatReply{}, errors.New("노드 id·주소가 필요하다")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.nodes[hb.ID]
	if n == nil {
		n = &Node{ID: hb.ID}
		s.nodes[hb.ID] = n
		s.cfg.Log.Info("새 데이터 노드", "id", hb.ID, "dc", dcName(hb.DC), "host", hostName(hb.Host, hb.ID), "url", hb.URL)
	} else if n.DC != dcName(hb.DC) || n.Host != hostName(hb.Host, hb.ID) {
		s.cfg.Log.Warn("데이터 노드의 위치가 바뀌었다 — 이미 든 그룹은 그대로 둔다", "id", hb.ID,
			"dc", n.DC+" → "+dcName(hb.DC), "host", n.Host+" → "+hostName(hb.Host, hb.ID))
	}
	if !s.isUp(n) || n.UpSince.IsZero() {
		n.UpSince = s.cfg.Now()
	}
	n.URL, n.DC, n.Host, n.CapacityBytes, n.FreeBytes = hb.URL, dcName(hb.DC), hostName(hb.Host, hb.ID), hb.CapacityBytes, hb.FreeBytes
	n.LastSeen = s.cfg.Now()
	n.Groups = hb.Groups
	n.Volumes = hb.Volumes
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO nodes(id, url, dc, host, capacity, free, last_seen, groups_json)
		VALUES (?,?,?,?,?,?,?,?)`, n.ID, n.URL, n.DC, n.Host,
		n.CapacityBytes, n.FreeBytes, n.LastSeen.UnixMilli(), encodeGroupCounts(n.Groups)); err != nil {
		return HeartbeatReply{}, err
	}
	if err := s.markSynced(n, hb.SyncedGroups); err != nil {
		return HeartbeatReply{}, err
	}
	if err := s.reconcileLocked(); err != nil {
		return HeartbeatReply{}, err
	}
	if err := s.forgetDropped(n); err != nil {
		return HeartbeatReply{}, err
	}
	return s.instructionsFor(n), nil
}

// Reconcile 은 주기적으로 불러 클러스터 맵을 맞춘다(노드가 다운되거나 새 그룹이 필요할 때).
func (s *Service) Reconcile() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reconcileLocked()
}

func (s *Service) reconcileLocked() error {
	if err := s.adoptReportedGroups(); err != nil {
		return err
	}
	if s.cfg.Now().Sub(s.started) < s.cfg.StartupGrace {
		return nil
	}
	if err := s.tendMoves(); err != nil {
		return err
	}
	if err := s.replaceLostMembers(); err != nil {
		return err
	}
	if err := s.fillUnderReplicated(); err != nil {
		return err
	}
	if err := s.createMissingGroups(groupKind{Scheme: SchemeReplica}, s.cfg.DesiredGroups); err != nil {
		return err
	}
	for _, p := range s.cfg.ECProfiles {
		if err := s.createMissingGroups(groupKind{Scheme: SchemeEC, Code: p.Code}, p.Groups); err != nil {
			return err
		}
	}
	if s.cfg.Rebalance {
		return s.rebalance()
	}
	return nil
}

// groupKind 는 그룹의 종류다: 복제, 또는 부호 하나의 소거 코드. 유지할 그룹 수와 배정 선호를 이 단위로 센다.
type groupKind struct {
	Scheme string
	Code   Code
}

func (k groupKind) String() string {
	if k.Scheme == SchemeEC {
		return "ec " + k.Code.String()
	}
	return k.Scheme
}

func kindOf(g *Group) groupKind { return groupKind{Scheme: g.Scheme, Code: g.Code} }

// createMissingGroups 는 kind 그룹이 want 개가 될 때까지 만든다. 노드가 모자라면 멈췄다가 다음에 다시 한다.
func (s *Service) createMissingGroups(kind groupKind, want int) error {
	for s.countGroups(kind) < want {
		g := &Group{Scheme: kind.Scheme, Code: kind.Code}
		size := s.groupSize(g)
		members := s.pickNodes(nil, size, s.spreadOf(g))
		if len(members) < size {
			return nil
		}
		if err := s.createGroup(s.nextGroupID(), kind, s.primaryFirst(members), nil); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) countGroups(kind groupKind) int {
	n := 0
	for _, g := range s.groups {
		if kindOf(g) == kind {
			n++
		}
	}
	return n
}

// groupSize 는 그룹이 갖춰야 할 구성원 수다. 소거 코드 그룹은 k+m 이고 구성원 순서가 곧 조각 번호다.
func (s *Service) groupSize(g *Group) int {
	if g.Scheme == SchemeEC {
		return g.Code.K + g.Code.M
	}
	return s.cfg.Replicas
}

// adoptReportedGroups 는 노드가 blob 을 갖고 있다고 알린 그룹이 맵에 없으면 그 노드를 구성원으로 그룹을 만든다.
// 3차 전 단일 노드의 데이터(그룹 1)가 이렇게 클러스터에 들어온다. 나머지 구성원은 복구로 채운다(3-2).
func (s *Service) adoptReportedGroups() error {
	for _, n := range s.upNodes() {
		for g, count := range n.Groups {
			if count == 0 || s.groups[g] != nil {
				continue
			}
			owner := []*Node{n}
			others := s.pickNodes(owner, s.cfg.Replicas-1, s.spreadOf(&Group{Scheme: SchemeReplica}))
			if err := s.createGroup(g, groupKind{Scheme: SchemeReplica}, append(owner, others...), map[string]string{n.ID: InSync}); err != nil {
				return err
			}
			s.cfg.Log.Info("기존 데이터의 그룹을 받아들였다", "group", g, "owner", n.ID, "blobs", count)
		}
	}
	return nil
}

// createGroup 은 그룹을 만든다. states 에 없는 구성원은 새 그룹이면 InSync(비어 있으니 이미 다 가졌다),
// 받아들인 그룹이면 Syncing(데이터를 채워야 한다)이다.
func (s *Service) createGroup(id uint32, kind groupKind, nodes []*Node, states map[string]string) error {
	g := &Group{ID: id, Scheme: kind.Scheme, Code: kind.Code, CreatedAt: s.cfg.Now()}
	for _, n := range nodes {
		state := InSync
		if states != nil {
			state = Syncing
			if st, ok := states[n.ID]; ok {
				state = st
			}
		}
		g.Members = append(g.Members, Member{NodeID: n.ID, State: state})
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO groups(id, created_at, scheme, data_shards, parity_shards) VALUES (?, ?, ?, ?, ?)`,
		id, s.cfg.Now().UnixMilli(), g.Scheme, g.Code.K, g.Code.M); err != nil {
		tx.Rollback()
		return err
	}
	for i, m := range g.Members {
		if _, err := tx.Exec(`INSERT INTO members VALUES (?,?,?,?)`, id, i, m.NodeID, m.State); err != nil {
			tx.Rollback()
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.groups[id] = g
	s.cfg.Log.Info("그룹 생성", "group", id, "kind", kind.String(), "members", memberIDs(g))
	return nil
}

func (s *Service) nextGroupID() uint32 {
	var max uint32
	for id := range s.groups {
		max = maxU32(max, id)
	}
	return max + 1
}

// pickNodes 는 already(그룹에 이미 든 구성원 — 내려간 노드도 그 DC 의 자리로 센다)에 더할 건강한 노드를 n 개 고른다.
// 지킬 것(spread.fits): 호스트가 already 와 겹치지 않고, 더해도 그 DC 의 구성원이 DC 상한(sp.cap)을 넘지 않는다.
// 하나씩 고르며 매번 이 순서로 비교한다:
//  0. 이 그룹의 구성원이 가장 적은 DC 의 노드 — DC 마다 고르게(3 DC 면 복제 1/1/1, 4+2 2/2/2, 8+4 4/4/4).
//  1. 이미 고른 노드들과 같은 그룹에 함께 들어 있는 횟수가 적은 노드 — 같은 노드 묶음이 여러 그룹에 되풀이되지
//     않게 한다. 묶음이 퍼져야 노드 둘을 잃었을 때 여러 그룹이 함께 다치지 않고, 복구도 여러 노드로 나뉜다.
//  2. 소속 그룹이 적은 노드, 3. 여유 공간이 큰 노드, 4. id.
//
// 지킬 것을 만족하는 노드가 모자라면: 클러스터 구성(알려진 모든 노드)으로도 DC 상한을 지킬 수 없을 때만(DC 하나뿐인
// 개발·테스트 구성 등, topologyAllows) 상한·호스트 분리를 포기하고 다른 노드를 쓴다(경고를 남긴다). 구성으로는 지킬 수
// 있는데 지금 노드가 모자란 것(DC 하나가 통째 내려감 등)이면 고르지 않는다 — 그룹은 모자란 채로 두고 노드가 돌아오길 기다린다.
func (s *Service) pickNodes(already []*Node, n int, sp spread) []*Node {
	used := map[string]bool{}
	picked := append([]*Node{}, already...)
	for _, a := range already {
		used[a.ID] = true
	}
	memberships := s.membershipCounts()
	together := s.togetherCounts()
	passes := 1
	if !s.topologyAllows(sp) {
		passes = 2
	}
	var out []*Node
	for pass := 0; pass < passes && len(out) < n; pass++ {
		for len(out) < n {
			dcs := dcCounts(picked)
			var best *Node
			bestShared := 0
			for _, c := range s.upNodes() {
				if used[c.ID] || (pass == 0 && !sp.fits(c, picked)) || !s.settled(c, sp.settle) {
					continue
				}
				shared := 0
				for _, p := range picked {
					shared += together[pairKey(c.ID, p.ID)]
				}
				if best == nil || dcs[c.DC] < dcs[best.DC] ||
					(dcs[c.DC] == dcs[best.DC] && better(c, shared, best, bestShared, memberships)) {
					best, bestShared = c, shared
				}
			}
			if best == nil {
				break
			}
			if pass == 1 {
				s.cfg.Log.Warn("클러스터가 작아 DC 상한·호스트 분리를 지킬 수 없다 — 그래도 그룹에 넣는다",
					"node", best.ID, "dc", best.DC, "host", best.Host, "dc_cap", sp.cap, "group_size", sp.size)
			}
			out = append(out, best)
			picked = append(picked, best)
			used[best.ID] = true
		}
	}
	return out
}

// spread 는 그룹 하나의 퍼뜨리기 규칙이다: 구성원 size 개, 한 DC 에 cap 개까지. settle 이 있으면 그만큼 계속 살아 있던
// 노드만 고른다(대체용, withSettle).
type spread struct {
	size, cap int
	settle    time.Duration
}

// withSettle 은 대체 후보를 NodeTimeout 넘게 살아 있던 노드로 묶는다. DC 가 통째 돌아올 때 먼저 하트비트를 보낸 호스트가
// 아직 하트비트 전인 같은 DC 의 호스트를 "대체"해 조각 하나를 통째 다시 만드는 일을 막는다(잠깐 내려갔던 노드는
// 몇 초 안에 함께 돌아온다). 새 그룹 만들기는 기동 유예가 같은 일을 한다.
func (sp spread) withSettle(d time.Duration) spread {
	sp.settle = d
	return sp
}

func (s *Service) settled(n *Node, d time.Duration) bool {
	return d <= 0 || !n.UpSince.After(s.cfg.Now().Add(-d))
}

// dcCap 은 한 DC 에 둘 수 있는 그룹 구성원 수다 — DC 하나를 통째 잃어도 데이터를 잃지 않는 최대치(spec 6.5절).
// 소거 코드 k+m 은 m(아무 m 조각을 잃어도 복원), 복제 r 은 r−1(사본 하나는 남는다).
func (s *Service) dcCap(g *Group) int {
	if g.Scheme == SchemeEC {
		return g.Code.M
	}
	return max(1, s.cfg.Replicas-1)
}

func (s *Service) spreadOf(g *Group) spread { return spread{size: s.groupSize(g), cap: s.dcCap(g)} }

// fits 는 노드 c 를 구성원 members 에 더해도 되는지다: 호스트가 겹치지 않고, c 의 DC 가 상한 아래다.
func (sp spread) fits(c *Node, members []*Node) bool {
	inDC := 0
	for _, m := range members {
		if m.ID == c.ID || (m.Host != "" && m.Host == c.Host) {
			return false
		}
		if m.DC == c.DC {
			inDC++
		}
	}
	return inDC < sp.cap
}

// topologyAllows 는 알려진 모든 노드(내려간 노드 포함)로 그룹 sp 를 DC 상한·호스트 분리를 지켜 만들 수 있는지다:
// Σ_DC min(상한, DC 의 호스트 수) ≥ 그룹 크기. 내려간 노드도 세는 건, DC 하나가 잠깐 통째 내려갔다고 상한을 버리고
// 다른 DC 로 대체하면 그 DC 들에 구성원이 몰려 다음 DC 장애에 데이터를 잃기 때문이다.
func (s *Service) topologyAllows(sp spread) bool {
	hosts := map[string]map[string]bool{}
	for _, n := range s.nodes {
		if hosts[n.DC] == nil {
			hosts[n.DC] = map[string]bool{}
		}
		hosts[n.DC][hostName(n.Host, n.ID)] = true
	}
	total := 0
	for _, h := range hosts {
		total += min(sp.cap, len(h))
	}
	return total >= sp.size
}

// dcCounts 는 노드들의 DC 별 수다.
func dcCounts(nodes []*Node) map[string]int {
	out := map[string]int{}
	for _, n := range nodes {
		out[n.DC]++
	}
	return out
}

func dcName(dc string) string {
	if dc == "" {
		return "default"
	}
	return dc
}

func hostName(host, id string) string {
	if host == "" {
		return id
	}
	return host
}

func better(c *Node, cShared int, b *Node, bShared int, memberships map[string]int) bool {
	if cShared != bShared {
		return cShared < bShared
	}
	if memberships[c.ID] != memberships[b.ID] {
		return memberships[c.ID] < memberships[b.ID]
	}
	if c.FreeBytes != b.FreeBytes {
		return c.FreeBytes > b.FreeBytes
	}
	return c.ID < b.ID
}

// togetherCounts 는 두 노드가 같은 복제 그룹에 함께 든 횟수다. 소거 코드 그룹은 모든 노드를 묶으므로 세지 않는다.
func (s *Service) togetherCounts() map[string]int {
	counts := map[string]int{}
	for _, g := range s.groups {
		if g.Scheme == SchemeEC {
			continue
		}
		for i, a := range g.Members {
			for _, b := range g.Members[i+1:] {
				counts[pairKey(a.NodeID, b.NodeID)]++
			}
		}
	}
	return counts
}

func pairKey(a, b string) string {
	if a > b {
		a, b = b, a
	}
	return a + "|" + b
}

// primaryFirst 는 주 노드 역할이 가장 적은 노드를 맨 앞(주 노드)에 둔다 — 주 노드가 받기·복제를 맡으므로
// 그룹마다 주 노드를 돌려 부하를 나눈다.
func (s *Service) primaryFirst(nodes []*Node) []*Node {
	primaries := map[string]int{}
	for _, g := range s.groups {
		if len(g.Members) > 0 {
			primaries[g.Members[0].NodeID]++
		}
	}
	best := 0
	for i, n := range nodes {
		if primaries[n.ID] < primaries[nodes[best].ID] {
			best = i
		}
	}
	out := append([]*Node{nodes[best]}, nodes[:best]...)
	return append(out, nodes[best+1:]...)
}

func (s *Service) membershipCounts() map[string]int {
	counts := map[string]int{}
	for _, g := range s.groups {
		for _, m := range g.Members {
			counts[m.NodeID]++
		}
	}
	return counts
}

func (s *Service) isUp(n *Node) bool {
	return n != nil && s.cfg.Now().Sub(n.LastSeen) <= s.cfg.NodeTimeout
}

func (s *Service) upNodes() []*Node {
	var out []*Node
	for _, n := range s.nodes {
		if s.isUp(n) {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// suspected 는 데이터 경로가 닿지 못했다고 알린 뒤 아직 하트비트가 오지 않은 노드다.
func (s *Service) suspected(n *Node) bool {
	return n != nil && n.SuspectedAt.After(n.LastSeen)
}

// writable 은 그룹이 쓰기를 받을 수 있는지다: 구성원이 다 찼고, 모두 동기화됐고, 모두 살아 있고 의심받지 않는다.
func (s *Service) writable(g *Group) bool {
	if len(g.Members) < s.groupSize(g) || g.Move != nil {
		return false // 구성원이 모자라거나, 옮기는 중이다(새 구성원이 목록을 다 받을 때까지 그룹을 얼린다)
	}
	if s.cfg.Now().Before(s.cooling[g.ID]) {
		return false // 쓰기 실패로 쉬는 중이다(CoolGroup)
	}
	for _, m := range g.Members {
		n := s.nodes[m.NodeID]
		if m.State != InSync || !s.isUp(n) || s.suspected(n) {
			return false
		}
	}
	return true
}

// CoolGroup 은 그룹 id 의 쓰기가 실패했다는 보고다. 탐침과 상관없이 WriteCooldown 동안 쓰기 배정에서 뺀다.
// 쓰기 배정에만 쓴다 — 읽기·대체·재균형은 보지 않는다. 쉼이 끝나면 저절로 돌아오고, 또 실패하면 다시 건다.
// 모르는 그룹이면 거짓.
func (s *Service) CoolGroup(id uint32, reporter string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.groups[id] == nil {
		return false
	}
	until := s.cfg.Now().Add(s.cfg.WriteCooldown)
	s.cooling[id] = until
	for g, t := range s.cooling { // 끝난 쉼은 버린다
		if !s.cfg.Now().Before(t) {
			delete(s.cooling, g)
		}
	}
	s.cfg.Log.Warn("쓰기 실패 보고 — 그룹을 잠깐 쓰기 배정에서 뺀다", "group", id, "reporter", reporter,
		"cooldown", s.cfg.WriteCooldown.String())
	return true
}

// Suspect 는 url 의 노드를 확인 없이 바로 의심으로 표시한다. 모르는 주소면 무시한다.
// 데이터 경로의 보고는 Report(확인 탐침을 거친다)로 받는다. 이것은 탐침이 확인한 뒤와 테스트가 쓴다.
func (s *Service) Suspect(url string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range s.nodes {
		if n.URL == url {
			n.SuspectedAt = s.cfg.Now()
			s.cfg.Log.Warn("데이터 경로가 노드 실패를 알렸다 — 다음 하트비트까지 쓰기 배정에서 뺀다", "node", n.ID)
			return true
		}
	}
	return false
}

// Assignment 는 쓰기 한 건의 대상이다. 주 노드가 받아 복제 그룹이면 Replicas 에 복제하고,
// 소거 코드 그룹이면 Code 로 인코딩해 Members(조각 순서, 0번이 주 노드)에 조각을 흩는다.
type Assignment struct {
	Group    uint32
	Scheme   string
	Code     Code // 소거 코드 그룹일 때만
	Primary  string
	Replicas []string
	Members  []string
}

// Assign 은 size 바이트 blob 을 쓸 그룹을 고른다. 선호 순서(preferenceFor)대로 종류마다 쓸 수 있는 그룹이 있는지 보고,
// 처음 찾은 종류의 그룹 중에서 돌아가며 고른다. 원하는 종류가 없으면 다음 종류로라도 쓴다(쓰기를 멈추지 않는다).
func (s *Service) Assign(size int64) (Assignment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var g *Group
	for _, kind := range s.preferenceFor(size) {
		if g = s.nextWritable(kind); g != nil {
			break
		}
	}
	if g == nil {
		return Assignment{}, ErrNoWritableGroup
	}
	a := Assignment{Group: g.ID, Scheme: g.Scheme, Code: g.Code, Primary: s.nodes[g.Members[0].NodeID].URL}
	for i, m := range g.Members {
		url := s.nodes[m.NodeID].URL
		a.Members = append(a.Members, url)
		if i > 0 && g.Scheme == SchemeReplica {
			a.Replicas = append(a.Replicas, url)
		}
	}
	return a, nil
}

// preferenceFor 는 size 바이트 blob 을 쓸 그룹 종류의 선호 순서다(spec 6.2절):
//
//	size < ECMinSize                  복제 → 소거 코드(좁은 부호부터)
//	ECMinSize ≤ size < ECWideMinSize  소거 코드(좁은 부호부터) → 복제
//	ECWideMinSize ≤ size              소거 코드(넓은 부호부터) → 복제
//
// 기본 설정(4+2, 8+4)이면 1 MiB 미만은 복제, 4 MiB 미만은 4+2, 그 이상은 8+4 다.
func (s *Service) preferenceFor(size int64) []groupKind {
	replica := groupKind{Scheme: SchemeReplica}
	var ec []groupKind
	for _, p := range s.cfg.ECProfiles {
		ec = append(ec, groupKind{Scheme: SchemeEC, Code: p.Code})
	}
	if size < s.cfg.ECMinSize {
		return append([]groupKind{replica}, ec...)
	}
	if size >= s.cfg.ECWideMinSize {
		for i, j := 0, len(ec)-1; i < j; i, j = i+1, j-1 {
			ec[i], ec[j] = ec[j], ec[i]
		}
	}
	return append(ec, replica)
}

func (s *Service) nextWritable(kind groupKind) *Group {
	var candidates []*Group
	for _, g := range s.sortedGroups() {
		if kindOf(g) == kind && s.writable(g) {
			candidates = append(candidates, g)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	g := candidates[s.nextRR%len(candidates)]
	s.nextRR++
	return g
}

// ClusterMap 은 API 서비스(데이터 라우팅)가 캐시하는 맵이다.
// API 는 groups 만 읽는다(ClusterMap.java). tree·nodes·balance 는 운영·측정용이다.
type ClusterMap struct {
	Groups []GroupView `json:"groups"`
	Nodes  []NodeView  `json:"nodes"`
	// Tree 는 교재 그림 9 의 가상 클러스터 맵: Root → DC → Host → Partition(볼륨 파일), spec 6.5절
	Tree TreeView `json:"tree"`
	// Balance 는 구성원 자리의 쏠림이다(재균형의 판단 근거, spec 9절). API 는 읽지 않는다 — 운영·측정용
	Balance BalanceView `json:"balance"`
}

type GroupView struct {
	ID     uint32 `json:"id"`
	Scheme string `json:"scheme"`
	// 소거 코드 그룹의 부호(데이터·패리티 조각 수). 복제 그룹이면 빠진다
	DataShards   int          `json:"data_shards,omitempty"`
	ParityShards int          `json:"parity_shards,omitempty"`
	Writable     bool         `json:"writable"`
	Members      []MemberView `json:"members"`
	// Moving 은 진행 중인 계획된 대체다. 옮기는 동안 Members 의 그 자리는 옛 노드(동기화됨, 읽기 대상) 그대로다
	Moving *MoveView `json:"moving,omitempty"`
	// DCs 는 DC 별 구성원 수, DCCap 은 한 DC 에 둘 수 있는 구성원 수(spec 6.5절). DCViolation 이면 어떤 DC 가 상한을
	// 넘었다 — 그 DC 를 통째 잃으면 이 그룹의 데이터를 잃는다(작은 클러스터에서 상한을 포기하고 만든 그룹)
	DCs         map[string]int `json:"dcs"`
	DCCap       int            `json:"dc_cap"`
	DCViolation bool           `json:"dc_violation"`
	// Degraded 는 그룹이 온전하지 않은 이유다(구성원 다운·재복제 중·대체 후보 없음). 온전하면 빠진다
	Degraded string `json:"degraded,omitempty"`
}

type MoveView struct {
	Position  int    `json:"position"`
	From      string `json:"from"`
	To        string `json:"to"`
	ToURL     string `json:"to_url"`
	StartedAt int64  `json:"started_at"`
	Copying   bool   `json:"copying"` // 기다림(RebalanceDrain)이 끝나 새 구성원에게 복사를 지시했다
}

type MemberView struct {
	NodeID  string `json:"node_id"`
	URL     string `json:"url"`
	State   string `json:"state"`
	Up      bool   `json:"up"`
	Suspect bool   `json:"suspect"`
}

type NodeView struct {
	ID            string         `json:"id"`
	URL           string         `json:"url"`
	DC            string         `json:"dc"`
	Host          string         `json:"host"`
	Up            bool           `json:"up"`
	Suspect       bool           `json:"suspect"`
	CapacityBytes uint64         `json:"capacity_bytes"`
	FreeBytes     uint64         `json:"free_bytes"`
	LastSeen      int64          `json:"last_seen"`
	Groups        map[string]int `json:"groups"`
}

// VolumeView 는 데이터 노드의 볼륨 파일 하나다(하트비트 보고, 교재 그림 9 의 Partition).
type VolumeView struct {
	ID     uint32 `json:"id"`
	Bytes  int64  `json:"bytes"`
	Blobs  int    `json:"blobs"`
	Sealed bool   `json:"sealed"` // 거짓이면 쓰기 볼륨(이어 쓰는 중)
}

// TreeView 는 가상 클러스터 맵의 뿌리다(Root). DC 이름 순.
type TreeView struct {
	DCs []DCView `json:"dcs"`
}

type DCView struct {
	Name    string     `json:"name"`
	NodesUp int        `json:"nodes_up"`
	Hosts   []HostView `json:"hosts"`
}

// HostView 는 호스트 하나다. 지금은 호스트 하나 = 데이터 노드 하나라 노드 정보를 함께 싣는다.
type HostView struct {
	Name       string       `json:"name"`
	NodeID     string       `json:"node_id"`
	URL        string       `json:"url"`
	Up         bool         `json:"up"`
	Suspect    bool         `json:"suspect"`
	Groups     []uint32     `json:"groups"`     // 이 노드가 구성원인 그룹(옮겨 받는 중인 그룹은 빠진다)
	Partitions []VolumeView `json:"partitions"` // 볼륨 파일들(쓰기 볼륨 + 봉인 볼륨)
}

func (s *Service) Map() ClusterMap {
	s.mu.Lock()
	defer s.mu.Unlock()
	var cm ClusterMap
	for _, g := range s.sortedGroups() {
		view := GroupView{ID: g.ID, Scheme: g.Scheme, DataShards: g.Code.K, ParityShards: g.Code.M, Writable: s.writable(g)}
		if mv := g.Move; mv != nil {
			view.Moving = &MoveView{Position: mv.Position, From: mv.From, To: mv.To, ToURL: urlOf(s.nodes[mv.To]),
				StartedAt: mv.StartedAt.UnixMilli(), Copying: s.moveCopying(mv)}
		}
		for _, m := range g.Members {
			n := s.nodes[m.NodeID]
			view.Members = append(view.Members, MemberView{NodeID: m.NodeID, URL: urlOf(n), State: m.State,
				Up: s.isUp(n), Suspect: s.suspected(n)})
		}
		view.DCs = dcCounts(s.memberNodes(g))
		view.DCCap = s.dcCap(g)
		for _, c := range view.DCs {
			view.DCViolation = view.DCViolation || c > view.DCCap
		}
		view.Degraded = s.degradedReason(g)
		cm.Groups = append(cm.Groups, view)
	}
	ids := make([]string, 0, len(s.nodes))
	for id := range s.nodes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		n := s.nodes[id]
		groups := map[string]int{}
		for g, c := range n.Groups {
			groups[strconv.FormatUint(uint64(g), 10)] = c
		}
		cm.Nodes = append(cm.Nodes, NodeView{ID: n.ID, URL: n.URL, DC: n.DC, Host: n.Host, Up: s.isUp(n),
			Suspect: s.suspected(n), CapacityBytes: n.CapacityBytes, FreeBytes: n.FreeBytes,
			LastSeen: n.LastSeen.UnixMilli(), Groups: groups})
	}
	cm.Tree = s.treeView()
	cm.Balance = s.balanceView()
	return cm
}

// treeView 는 Root → DC → Host → Partition 나무다. 호스트는 DC 안에서 이름 순.
func (s *Service) treeView() TreeView {
	memberOf := map[string][]uint32{}
	for _, g := range s.sortedGroups() {
		for _, m := range g.Members {
			memberOf[m.NodeID] = append(memberOf[m.NodeID], g.ID)
		}
	}
	byDC := map[string]*DCView{}
	for _, n := range s.nodes {
		dc := byDC[n.DC]
		if dc == nil {
			dc = &DCView{Name: n.DC, Hosts: []HostView{}}
			byDC[n.DC] = dc
		}
		up := s.isUp(n)
		if up {
			dc.NodesUp++
		}
		h := HostView{Name: n.Host, NodeID: n.ID, URL: n.URL, Up: up, Suspect: s.suspected(n),
			Groups: memberOf[n.ID], Partitions: n.Volumes}
		if h.Groups == nil {
			h.Groups = []uint32{}
		}
		if h.Partitions == nil {
			h.Partitions = []VolumeView{}
		}
		dc.Hosts = append(dc.Hosts, h)
	}
	tree := TreeView{DCs: []DCView{}}
	for _, dc := range byDC {
		sort.Slice(dc.Hosts, func(i, j int) bool {
			if dc.Hosts[i].Name != dc.Hosts[j].Name {
				return naturalLess(dc.Hosts[i].Name, dc.Hosts[j].Name)
			}
			return dc.Hosts[i].NodeID < dc.Hosts[j].NodeID
		})
		tree.DCs = append(tree.DCs, *dc)
	}
	sort.Slice(tree.DCs, func(i, j int) bool { return naturalLess(tree.DCs[i].Name, tree.DCs[j].Name) })
	return tree
}

// naturalLess 는 끝의 숫자를 수로 비교한다(dn2 < dn10).
func naturalLess(a, b string) bool {
	ap, an := splitTrailingNumber(a)
	bp, bn := splitTrailingNumber(b)
	if ap != bp || an < 0 || bn < 0 {
		return a < b
	}
	return an < bn
}

func splitTrailingNumber(s string) (string, int) {
	i := len(s)
	for i > 0 && s[i-1] >= '0' && s[i-1] <= '9' {
		i--
	}
	if i == len(s) {
		return s, -1
	}
	n, err := strconv.Atoi(s[i:])
	if err != nil {
		return s, -1
	}
	return s[:i], n
}

// memberNodes 는 그룹 구성원의 노드다(맵에 없는 노드는 위치를 모르는 빈 노드).
func (s *Service) memberNodes(g *Group) []*Node {
	var out []*Node
	for _, m := range g.Members {
		if n := s.nodes[m.NodeID]; n != nil {
			out = append(out, n)
		} else {
			out = append(out, &Node{ID: m.NodeID})
		}
	}
	return out
}

// degradedReason 은 그룹이 온전하지 않은 이유다(온전하면 ""). ReplaceAfter 를 넘긴 다운 구성원이 남아 있다는 건 조정이
// 대체 후보를 찾지 못했다는 뜻이다 — DC 상한·호스트 분리를 지키는 후보가 없다(DC 가 통째 내려갔거나 예비 호스트가 없다).
func (s *Service) degradedReason(g *Group) string {
	var reasons []string
	if missing := s.groupSize(g) - len(g.Members); missing > 0 {
		reasons = append(reasons, fmt.Sprintf("구성원 %d 자리 모자람", missing))
	}
	now := s.cfg.Now()
	for _, m := range g.Members {
		n := s.nodes[m.NodeID]
		switch {
		case !s.isUp(n) && now.Sub(lastSeen(n)) > s.cfg.ReplaceAfter:
			reasons = append(reasons, m.NodeID+" 다운 — DC 상한·호스트 분리를 지키는 대체 후보 없음")
		case !s.isUp(n):
			reasons = append(reasons, m.NodeID+" 다운(대체 대기)")
		case m.State == Syncing:
			reasons = append(reasons, m.NodeID+" 재복제 중")
		}
	}
	return strings.Join(reasons, "; ")
}

func (s *Service) sortedGroups() []*Group {
	out := make([]*Group, 0, len(s.groups))
	for _, g := range s.groups {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func urlOf(n *Node) string {
	if n == nil {
		return ""
	}
	return n.URL
}

func memberIDs(g *Group) []string {
	var ids []string
	for _, m := range g.Members {
		ids = append(ids, m.NodeID)
	}
	return ids
}

func maxU32(a, b uint32) uint32 {
	if a > b {
		return a
	}
	return b
}

func encodeGroupCounts(groups map[uint32]int) string {
	b, _ := json.Marshal(groups)
	return string(b)
}

func decodeGroupCounts(raw string) map[uint32]int {
	var out map[uint32]int
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return map[uint32]int{}
	}
	return out
}

// String 은 로그용이다.
func (a Assignment) String() string {
	return fmt.Sprintf("group=%d scheme=%s code=%s primary=%s replicas=%v members=%v", a.Group, a.Scheme, a.Code, a.Primary,
		a.Replicas, a.Members)
}

// migrateNodeZone 은 3-8 전의 nodes 표(zone 열 하나)를 dc·host 로 바꾼다. 옛 zone 은 DC 로 옮긴다 — 노드마다 zone 이
// 달랐으므로 노드마다 DC 가 하나인 맵이 되고, 다음 하트비트가 실제 DC·호스트로 고친다. nodes 표는 하트비트로 다시
// 채워지는 캐시라 정확히 옮길 필요는 없지만, 내려간 노드의 마지막 하트비트 시각(대체 판단)을 지키려고 지우지 않는다.
func migrateNodeZone(db *sql.DB) error {
	cols, err := columnNames(db, "nodes")
	if err != nil || !cols["zone"] {
		return err
	}
	for _, col := range []string{"dc", "host"} {
		if err := addColumnIfMissing(db, "nodes", col, `TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if _, err := db.Exec(`UPDATE nodes SET dc = zone WHERE dc = ''`); err != nil {
		return err
	}
	_, err = db.Exec(`ALTER TABLE nodes DROP COLUMN zone`)
	return err
}

func columnNames(db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

// addColumnIfMissing 은 오래된 placement.db 에 열을 더한다(작은 마이그레이션).
func addColumnIfMissing(db *sql.DB, table, column, definition string) error {
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	_, err = db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, table, column, definition))
	return err
}
