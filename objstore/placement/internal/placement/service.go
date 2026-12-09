// Package placement 는 배치 서비스다(spec/objstore-design.md 10절, 교재 9장 "배치 서비스").
//
// 데이터 노드의 하트비트로 가상 클러스터 맵을 유지하고, 서로 다른 장애 도메인(zone)의 노드를 묶어
// 복제 그룹을 만들고, 쓰기마다 쓸 수 있는 그룹을 정해 준다. 상태는 자체 SQLite 에 둔다.
package placement

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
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
	// ECGroups 는 유지할 소거 코드(4+2, 6노드) 그룹 수다. 기본 0(끔). spec 10.9절
	ECGroups int
	// ECMinSize 이상인 blob 은 쓸 수 있는 소거 코드 그룹이 있으면 그리로 보낸다. 작은 blob 은 복제가 낫다
	// (조각 6개의 헤더·요청 비용, 작은 Range 읽기도 조각 주인을 거쳐야 한다). 기본 1 MiB
	ECMinSize   int64
	NodeTimeout time.Duration // 하트비트가 이만큼 없으면 다운. 기본 15s(교재의 예)
	// StartupGrace 동안은 새 그룹을 만들지 않는다 — 기존 노드가 자기 그룹을 먼저 알릴 시간을 준다.
	StartupGrace time.Duration
	// ReplaceAfter 넘게 다운인 구성원은 다른 노드로 대체하고 재복제한다. 기본 5m — 배포·재기동처럼 잠깐
	// 내려간 노드 때문에 그룹 전체를 다시 복제하지 않으려고 다운 판정(NodeTimeout)보다 길게 둔다.
	ReplaceAfter time.Duration
	Now          func() time.Time
	Log          *slog.Logger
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
	if c.NodeTimeout <= 0 {
		c.NodeTimeout = 15 * time.Second
	}
	if c.ReplaceAfter <= 0 {
		c.ReplaceAfter = 5 * time.Minute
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
	ID            string
	URL           string
	Zone          string
	CapacityBytes uint64
	FreeBytes     uint64
	LastSeen      time.Time
	Groups        map[uint32]int // 그룹 id → 노드가 가진 blob 수(하트비트 보고)
	// SuspectedAt 은 데이터 경로(API)가 이 노드에 닿지 못했다고 알린 시각이다. 그 뒤 하트비트가 오기 전까지는
	// 쓰기 배정에서 뺀다 — 하트비트 시간 초과(다운 판정)를 기다리지 않고 쓰기를 살리려고. 저장하지 않는다.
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
	SchemeEC      = "ec"      // 리드-솔로몬 4+2
)

// ecShards 는 소거 코드 그룹의 구성원 수(데이터 4 + 패리티 2)다.
const ecShards = 6

type Group struct {
	ID      uint32
	Scheme  string
	Members []Member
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
  id TEXT PRIMARY KEY, url TEXT NOT NULL, zone TEXT NOT NULL,
  capacity INTEGER NOT NULL, free INTEGER NOT NULL, last_seen INTEGER NOT NULL, groups_json TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS groups (id INTEGER PRIMARY KEY, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS members (
  group_id INTEGER NOT NULL, position INTEGER NOT NULL, node_id TEXT NOT NULL, state TEXT NOT NULL,
  PRIMARY KEY (group_id, position));
CREATE TABLE IF NOT EXISTS former_members (group_id INTEGER NOT NULL, node_id TEXT NOT NULL,
  PRIMARY KEY (group_id, node_id));`); err != nil {
		db.Close()
		return nil, err
	}
	// 3-3 전에 만든 placement.db 에는 scheme 열이 없다 — 있던 그룹은 모두 복제 그룹이다.
	if err := addColumnIfMissing(db, "groups", "scheme", `TEXT NOT NULL DEFAULT 'replica'`); err != nil {
		db.Close()
		return nil, err
	}
	s := &Service{cfg: cfg, db: db, started: cfg.Now(), nodes: map[string]*Node{}, groups: map[uint32]*Group{},
		formerMembers: map[uint32]map[string]bool{}}
	if err := s.load(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Service) Close() error { return s.db.Close() }

func (s *Service) load() error {
	rows, err := s.db.Query(`SELECT id, url, zone, capacity, free, last_seen, groups_json FROM nodes`)
	if err != nil {
		return err
	}
	for rows.Next() {
		n := &Node{}
		var lastSeen int64
		var groupsJSON string
		if err := rows.Scan(&n.ID, &n.URL, &n.Zone, &n.CapacityBytes, &n.FreeBytes, &lastSeen, &groupsJSON); err != nil {
			rows.Close()
			return err
		}
		n.LastSeen = time.UnixMilli(lastSeen)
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
	rows, err = s.db.Query(`SELECT g.id, g.scheme, m.node_id, m.state FROM groups g JOIN members m ON m.group_id = g.id
		ORDER BY g.id, m.position`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id uint32
		var scheme string
		var m Member
		if err := rows.Scan(&id, &scheme, &m.NodeID, &m.State); err != nil {
			return err
		}
		g := s.groups[id]
		if g == nil {
			g = &Group{ID: id, Scheme: scheme}
			s.groups[id] = g
		}
		g.Members = append(g.Members, m)
	}
	return rows.Err()
}

// HeartbeatReport 는 데이터 노드가 보낸 상태다.
type HeartbeatReport struct {
	ID            string
	URL           string
	Zone          string
	CapacityBytes uint64
	FreeBytes     uint64
	Groups        map[uint32]int
	SyncedGroups  []uint32 // 재복제를 다 마친 그룹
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
		s.cfg.Log.Info("새 데이터 노드", "id", hb.ID, "zone", hb.Zone, "url", hb.URL)
	}
	n.URL, n.Zone, n.CapacityBytes, n.FreeBytes = hb.URL, hb.Zone, hb.CapacityBytes, hb.FreeBytes
	n.LastSeen = s.cfg.Now()
	n.Groups = hb.Groups
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO nodes VALUES (?,?,?,?,?,?,?)`, n.ID, n.URL, n.Zone,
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
	if err := s.replaceLostMembers(); err != nil {
		return err
	}
	if err := s.fillUnderReplicated(); err != nil {
		return err
	}
	if err := s.createMissingGroups(SchemeReplica, s.cfg.DesiredGroups); err != nil {
		return err
	}
	return s.createMissingGroups(SchemeEC, s.cfg.ECGroups)
}

// createMissingGroups 는 scheme 그룹이 want 개가 될 때까지 만든다. 노드가 모자라면 멈췄다가 다음에 다시 한다.
func (s *Service) createMissingGroups(scheme string, want int) error {
	for s.countGroups(scheme) < want {
		size := s.groupSize(&Group{Scheme: scheme})
		members := s.pickNodes(nil, size)
		if len(members) < size {
			return nil
		}
		if err := s.createGroup(s.nextGroupID(), scheme, s.primaryFirst(members), nil); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) countGroups(scheme string) int {
	n := 0
	for _, g := range s.groups {
		if g.Scheme == scheme {
			n++
		}
	}
	return n
}

// groupSize 는 그룹이 갖춰야 할 구성원 수다. 소거 코드 그룹은 구성원 순서가 곧 조각 번호다.
func (s *Service) groupSize(g *Group) int {
	if g.Scheme == SchemeEC {
		return ecShards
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
			others := s.pickNodes(owner, s.cfg.Replicas-1)
			if err := s.createGroup(g, SchemeReplica, append(owner, others...), map[string]string{n.ID: InSync}); err != nil {
				return err
			}
			s.cfg.Log.Info("기존 데이터의 그룹을 받아들였다", "group", g, "owner", n.ID, "blobs", count)
		}
	}
	return nil
}

// createGroup 은 그룹을 만든다. states 에 없는 구성원은 새 그룹이면 InSync(비어 있으니 이미 다 가졌다),
// 받아들인 그룹이면 Syncing(데이터를 채워야 한다)이다.
func (s *Service) createGroup(id uint32, scheme string, nodes []*Node, states map[string]string) error {
	g := &Group{ID: id, Scheme: scheme}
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
	if _, err := tx.Exec(`INSERT INTO groups(id, created_at, scheme) VALUES (?, ?, ?)`, id, s.cfg.Now().UnixMilli(), scheme); err != nil {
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
	s.cfg.Log.Info("그룹 생성", "group", id, "scheme", scheme, "members", memberIDs(g))
	return nil
}

func (s *Service) nextGroupID() uint32 {
	var max uint32
	for id := range s.groups {
		max = maxU32(max, id)
	}
	return max + 1
}

// pickNodes 는 already 와 다른 zone 의 건강한 노드를 n 개 고른다. 하나씩 고르며 매번 이 순서로 비교한다:
//  1. 이미 고른 노드들과 같은 그룹에 함께 들어 있는 횟수가 적은 노드 — 같은 노드 묶음이 여러 그룹에 되풀이되지
//     않게 한다. 묶음이 퍼져야 노드 둘을 잃었을 때 여러 그룹이 함께 다치지 않고, 복구도 여러 노드로 나뉜다.
//  2. 소속 그룹이 적은 노드, 3. 여유 공간이 큰 노드, 4. id.
//
// zone 이 모자라면 같은 zone 이라도 다른 노드를 쓴다(장애 도메인 분리를 포기하는 것이므로 경고를 남긴다).
func (s *Service) pickNodes(already []*Node, n int) []*Node {
	used := map[string]bool{}
	usedZones := map[string]bool{}
	picked := append([]*Node{}, already...)
	for _, a := range already {
		used[a.ID], usedZones[a.Zone] = true, true
	}
	memberships := s.membershipCounts()
	together := s.togetherCounts()
	var out []*Node
	for pass := 0; pass < 2 && len(out) < n; pass++ {
		for len(out) < n {
			var best *Node
			bestShared := 0
			for _, c := range s.upNodes() {
				if used[c.ID] || (pass == 0 && usedZones[c.Zone]) {
					continue
				}
				shared := 0
				for _, p := range picked {
					shared += together[pairKey(c.ID, p.ID)]
				}
				if best == nil || better(c, shared, best, bestShared, memberships) {
					best, bestShared = c, shared
				}
			}
			if best == nil {
				break
			}
			if pass == 1 {
				s.cfg.Log.Warn("zone 이 모자라 같은 zone 의 노드를 한 그룹에 넣는다", "node", best.ID, "zone", best.Zone)
			}
			out = append(out, best)
			picked = append(picked, best)
			used[best.ID], usedZones[best.Zone] = true, true
		}
	}
	return out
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
	if len(g.Members) < s.groupSize(g) {
		return false
	}
	for _, m := range g.Members {
		n := s.nodes[m.NodeID]
		if m.State != InSync || !s.isUp(n) || s.suspected(n) {
			return false
		}
	}
	return true
}

// Suspect 는 데이터 경로가 url 의 노드에 닿지 못했다고 알린다. 모르는 주소면 무시한다.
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
// 소거 코드 그룹이면 Members(조각 순서, 0번이 주 노드)에 조각을 흩는다.
type Assignment struct {
	Group    uint32
	Scheme   string
	Primary  string
	Replicas []string
	Members  []string
}

// Assign 은 size 바이트 blob 을 쓸 그룹을 고른다. ECMinSize 이상이고 쓸 수 있는 소거 코드 그룹이 있으면 그 중에서,
// 아니면 복제 그룹 중에서 돌아가며 고른다. 원하는 방식의 그룹이 없으면 다른 방식으로라도 쓴다.
func (s *Service) Assign(size int64) (Assignment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	preferred, fallback := SchemeReplica, SchemeEC
	if size >= s.cfg.ECMinSize {
		preferred, fallback = SchemeEC, SchemeReplica
	}
	g := s.nextWritable(preferred)
	if g == nil {
		g = s.nextWritable(fallback)
	}
	if g == nil {
		return Assignment{}, ErrNoWritableGroup
	}
	a := Assignment{Group: g.ID, Scheme: g.Scheme, Primary: s.nodes[g.Members[0].NodeID].URL}
	for i, m := range g.Members {
		url := s.nodes[m.NodeID].URL
		a.Members = append(a.Members, url)
		if i > 0 && g.Scheme == SchemeReplica {
			a.Replicas = append(a.Replicas, url)
		}
	}
	return a, nil
}

func (s *Service) nextWritable(scheme string) *Group {
	var candidates []*Group
	for _, g := range s.sortedGroups() {
		if g.Scheme == scheme && s.writable(g) {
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
type ClusterMap struct {
	Groups []GroupView `json:"groups"`
	Nodes  []NodeView  `json:"nodes"`
}

type GroupView struct {
	ID       uint32       `json:"id"`
	Scheme   string       `json:"scheme"`
	Writable bool         `json:"writable"`
	Members  []MemberView `json:"members"`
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
	Zone          string         `json:"zone"`
	Up            bool           `json:"up"`
	CapacityBytes uint64         `json:"capacity_bytes"`
	FreeBytes     uint64         `json:"free_bytes"`
	LastSeen      int64          `json:"last_seen"`
	Groups        map[string]int `json:"groups"`
}

func (s *Service) Map() ClusterMap {
	s.mu.Lock()
	defer s.mu.Unlock()
	var cm ClusterMap
	for _, g := range s.sortedGroups() {
		view := GroupView{ID: g.ID, Scheme: g.Scheme, Writable: s.writable(g)}
		for _, m := range g.Members {
			n := s.nodes[m.NodeID]
			view.Members = append(view.Members, MemberView{NodeID: m.NodeID, URL: urlOf(n), State: m.State,
				Up: s.isUp(n), Suspect: s.suspected(n)})
		}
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
		cm.Nodes = append(cm.Nodes, NodeView{ID: n.ID, URL: n.URL, Zone: n.Zone, Up: s.isUp(n),
			CapacityBytes: n.CapacityBytes, FreeBytes: n.FreeBytes, LastSeen: n.LastSeen.UnixMilli(), Groups: groups})
	}
	return cm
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
	return fmt.Sprintf("group=%d scheme=%s primary=%s replicas=%v members=%v", a.Group, a.Scheme, a.Primary, a.Replicas, a.Members)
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
