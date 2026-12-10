package placement

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// 3-8: 가상 클러스터 맵(교재 그림 9: Root → DC → Host → Partition)과 DC 상한(spec 6.5절).
//
// DC 상한 = 한 DC 에 둘 수 있는 그룹 구성원 수 = 소거 코드 m, 복제 r−1. DC 하나를 통째 잃어도 데이터를 잃지 않는다.

// threeDCs 는 DC 3개 × 호스트 5개(dn1~5 dc1, dn6~10 dc2, dn11~15 dc3)다 — compose 와 같다.
func threeDCs() [][2]string {
	var out [][2]string
	for i := 1; i <= 15; i++ {
		out = append(out, [2]string{fmt.Sprintf("dn%d", i), fmt.Sprintf("dc%d", (i-1)/5+1)})
	}
	return out
}

var dcProfiles = []ECProfile{{Code: Code{K: 4, M: 2}, Groups: 1}, {Code: Code{K: 8, M: 4}, Groups: 1}}

// warnLog 는 경고 메시지를 모은다.
type warnLog struct {
	mu   sync.Mutex
	msgs []string
}

func (h *warnLog) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }
func (h *warnLog) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.msgs = append(h.msgs, r.Message)
	return nil
}
func (h *warnLog) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *warnLog) WithGroup(string) slog.Handler      { return h }

func (h *warnLog) count(substr string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, m := range h.msgs {
		if strings.Contains(m, substr) {
			n++
		}
	}
	return n
}

// dcCluster 는 nodes 를 띄우고 기동 유예가 지나 그룹이 만들어진 클러스터다. 노드는 볼륨 둘(쓰기 1, 봉인 1)을 보고한다.
type dcCluster struct {
	t     *testing.T
	s     *Service
	clock *fakeClock
	nodes [][2]string
	down  map[string]bool
	warns *warnLog
}

func newDCCluster(t *testing.T, nodes [][2]string, cfg Config) *dcCluster {
	t.Helper()
	c := &dcCluster{t: t, clock: &fakeClock{now: time.Unix(1_000_000, 0)}, nodes: nodes, down: map[string]bool{},
		warns: &warnLog{}}
	cfg.StartupGrace = time.Second
	cfg.Log = slog.New(c.warns)
	c.s = open(t, t.TempDir(), c.clock, cfg)
	c.beatAll()
	c.clock.advance(2 * time.Second)
	c.beatAll()
	return c
}

func (c *dcCluster) beatAll() {
	c.t.Helper()
	for _, n := range c.nodes {
		if c.down[n[0]] {
			continue
		}
		_, err := c.s.Heartbeat(HeartbeatReport{ID: n[0], URL: "http://" + n[0], DC: n[1], FreeBytes: 100,
			Volumes: []VolumeView{{ID: 1, Bytes: 1 << 30, Blobs: 10, Sealed: true}, {ID: 2, Bytes: 4096, Blobs: 1}}})
		if err != nil {
			c.t.Fatal(err)
		}
	}
}

// syncAll 은 Syncing 구성원이 모두 재복제를 마쳤다고 알린다.
func (c *dcCluster) syncAll() {
	c.t.Helper()
	synced := map[string][]uint32{}
	for _, g := range c.s.Map().Groups {
		for _, m := range g.Members {
			if m.State == Syncing {
				synced[m.NodeID] = append(synced[m.NodeID], g.ID)
			}
		}
	}
	for id, groups := range synced {
		if _, err := c.s.Heartbeat(HeartbeatReport{ID: id, URL: "http://" + id, DC: c.dcOf(id), FreeBytes: 100,
			SyncedGroups: groups}); err != nil {
			c.t.Fatal(err)
		}
	}
}

// pass 는 시간을 d 만큼 보내며 5초마다 살아 있는 노드의 하트비트를 보낸다.
func (c *dcCluster) pass(d time.Duration) {
	c.t.Helper()
	for d > 0 {
		x := min(d, 5*time.Second)
		c.clock.advance(x)
		c.beatAll()
		d -= x
	}
}

func (c *dcCluster) dcOf(id string) string {
	for _, n := range c.nodes {
		if n[0] == id {
			return n[1]
		}
	}
	return ""
}

func wantDCs(t *testing.T, g GroupView, want map[string]int) {
	t.Helper()
	if len(g.DCs) != len(want) {
		t.Fatalf("그룹 %d(%s %d+%d) DC 분포 %v, 기대 %v", g.ID, g.Scheme, g.DataShards, g.ParityShards, g.DCs, want)
	}
	for dc, n := range want {
		if g.DCs[dc] != n {
			t.Fatalf("그룹 %d(%s %d+%d) DC 분포 %v, 기대 %v", g.ID, g.Scheme, g.DataShards, g.ParityShards, g.DCs, want)
		}
	}
	if g.DCViolation {
		t.Fatalf("그룹 %d 가 DC 상한을 넘었다고 한다 %+v", g.ID, g)
	}
}

// DC 3개 × 호스트 5개면 복제 1/1/1, 4+2 2/2/2, 8+4 4/4/4 로 고르게 퍼진다. 상한(2·2·4)도 지킨다. 경고 없음.
func TestGroupsSpreadEvenlyOverDCs(t *testing.T) {
	c := newDCCluster(t, threeDCs(), Config{DesiredGroups: 4, ECProfiles: dcProfiles})
	cm := c.s.Map()
	if len(cm.Groups) != 6 {
		t.Fatalf("그룹 %d개", len(cm.Groups))
	}
	for _, g := range cm.Groups {
		per := 1 // 복제
		cap := 2
		if g.Scheme == SchemeEC {
			per, cap = (g.DataShards+g.ParityShards)/3, g.ParityShards
		}
		if g.DCCap != cap {
			t.Fatalf("그룹 %d 상한 %d, 기대 %d", g.ID, g.DCCap, cap)
		}
		wantDCs(t, g, map[string]int{"dc1": per, "dc2": per, "dc3": per})
		if g.Degraded != "" || !g.Writable {
			t.Fatalf("온전한 그룹 %+v", g)
		}
	}
	if n := c.warns.count("DC 상한"); n != 0 {
		t.Fatalf("상한을 지킬 수 있는데 경고 %d번", n)
	}
}

// 맵의 나무: Root → DC(3) → Host(5씩) → Partition(하트비트로 보고한 볼륨). 호스트는 노드 id 가 기본값이고,
// 구성원인 그룹을 싣는다.
func TestClusterMapTree(t *testing.T) {
	c := newDCCluster(t, threeDCs(), Config{DesiredGroups: 4, ECProfiles: dcProfiles})
	cm := c.s.Map()
	tree := cm.Tree
	if len(tree.DCs) != 3 {
		t.Fatalf("DC %+v", tree.DCs)
	}
	seats := 0
	for i, dc := range tree.DCs {
		if dc.Name != fmt.Sprintf("dc%d", i+1) || dc.NodesUp != 5 || len(dc.Hosts) != 5 {
			t.Fatalf("DC %+v", dc)
		}
		for j, h := range dc.Hosts {
			want := fmt.Sprintf("dn%d", i*5+j+1) // dn2 < dn10 — 수로 정렬
			if h.Name != want || h.NodeID != want || !h.Up || h.Suspect {
				t.Fatalf("호스트 %+v, 기대 %s", h, want)
			}
			if len(h.Partitions) != 2 || !h.Partitions[0].Sealed || h.Partitions[1].Sealed || h.Partitions[0].Blobs != 10 {
				t.Fatalf("파티션 %+v", h.Partitions)
			}
			seats += len(h.Groups)
		}
	}
	if seats != 4*3+6+12 {
		t.Fatalf("나무의 그룹 자리 %d", seats)
	}
	for _, n := range cm.Nodes {
		if n.DC != c.dcOf(n.ID) || n.Host != n.ID {
			t.Fatalf("노드 %+v", n)
		}
	}
	// 노드를 멈추면 나무에서 내려간 것으로 보인다
	c.down["dn7"] = true
	c.pass(20 * time.Second)
	for _, h := range c.s.Map().Tree.DCs[1].Hosts {
		if h.Name == "dn7" && h.Up {
			t.Fatal("내려간 노드가 나무에서 살아 있다")
		}
	}
	if c.s.Map().Tree.DCs[1].NodesUp != 4 {
		t.Fatal("dc2 살아 있는 노드 4개")
	}
}

// DC 상한을 지킬 수 없는 작은 클러스터(DC 하나, 또는 4+2 를 DC 둘에 3+3)에서는 경고를 남기고 그래도 만든다.
// 맵은 그 그룹을 dc_violation 으로 보여 준다.
func TestSmallClusterFallsBackWithWarning(t *testing.T) {
	single := [][2]string{{"dn1", ""}, {"dn2", ""}, {"dn3", ""}}
	c := newDCCluster(t, single, Config{DesiredGroups: 1})
	g := c.s.Map().Groups
	if len(g) != 1 || len(g[0].Members) != 3 || !g[0].Writable {
		t.Fatalf("DC 하나여도 그룹을 만든다 %+v", g)
	}
	if g[0].DCs["default"] != 3 || !g[0].DCViolation {
		t.Fatalf("DC 가 비면 default, 상한(2) 넘음 %+v", g[0])
	}
	if c.warns.count("DC 상한") == 0 {
		t.Fatal("상한을 포기했는데 경고가 없다")
	}

	// 4+2 를 DC 둘(3+3)에: 어느 DC 를 잃어도 조각 3개를 잃어 복원할 수 없다 — 상한 2 를 지킬 수 없다
	two := [][2]string{{"dn1", "x"}, {"dn2", "x"}, {"dn3", "x"}, {"dn4", "y"}, {"dn5", "y"}, {"dn6", "y"}}
	c = newDCCluster(t, two, Config{DesiredGroups: 1, ECProfiles: []ECProfile{{Code: DefaultCode, Groups: 1}}})
	ec := ecGroupOf(t, c.s, 4, 2)
	if ec.DCs["x"] != 3 || ec.DCs["y"] != 3 || !ec.DCViolation {
		t.Fatalf("4+2 를 DC 둘에 3+3 %+v", ec)
	}
	// 복제 3 은 DC 둘에 2+1 — 상한 2 를 지킨다
	for _, g := range c.s.Map().Groups {
		if g.Scheme == SchemeReplica && (g.DCViolation || len(g.DCs) != 2) {
			t.Fatalf("복제는 DC 둘에 2+1 %+v", g)
		}
	}
}

// 호스트 하나를 잃으면 그 노드가 든 모든 그룹이 같은 DC 의 예비 호스트로 대체된다(다른 DC 는 이미 상한이라).
func TestLostHostIsReplacedWithinItsDC(t *testing.T) {
	c := newDCCluster(t, threeDCs(), Config{DesiredGroups: 4, ECProfiles: dcProfiles, ReplaceAfter: time.Minute})
	before := map[uint32]int{} // 그룹 → dn3 의 자리
	for _, g := range c.s.Map().Groups {
		for i, m := range g.Members {
			if m.NodeID == "dn3" {
				before[g.ID] = i
			}
		}
	}
	if len(before) == 0 {
		t.Fatal("dn3 가 든 그룹이 없다")
	}
	c.down["dn3"] = true
	c.pass(30 * time.Second)
	if g := groupOf(t, c.s, firstKey(before)); !strings.Contains(g.Degraded, "dn3 다운(대체 대기)") {
		t.Fatalf("대체 전 이유 %q", g.Degraded)
	}
	c.pass(time.Minute)
	for id, pos := range before {
		g := groupOf(t, c.s, id)
		rep := g.Members[pos]
		if rep.NodeID == "dn3" || rep.State != Syncing || c.dcOf(rep.NodeID) != "dc1" {
			t.Fatalf("그룹 %d 의 dn3 자리는 dc1 의 다른 호스트가 받아야 한다 %+v", id, g)
		}
		if g.DCViolation || !strings.Contains(g.Degraded, "재복제 중") {
			t.Fatalf("그룹 %+v", g)
		}
	}
	if n := c.warns.count("대체할 노드가 없다"); n != 0 {
		t.Fatalf("예비 호스트가 있는데 경고 %d번", n)
	}
}

// DC 하나가 통째 내려가면:
//   - 소거 코드 그룹(4+2 는 2/2/2, 8+4 는 4/4/4)은 다른 DC 가 모두 상한이라 대체하지 않는다. 모자란 채로(읽기만) 남고
//     맵에 이유가 실린다. 경고는 자리마다 한 번.
//   - 복제 그룹(1/1/1, 상한 2)은 남은 DC 에 하나 더 둘 수 있어 대체된다(0/1/2 — 그래도 어느 DC 를 잃든 사본이 남는다).
//
// 쓰기는 대체 전까지 모든 그룹이 내려간 DC 에 걸쳐 있어 배정할 곳이 없고, 복제 그룹 재복제가 끝나면 모든 크기가 복제로
// 폴백한다. DC 가 돌아오면 소거 코드 그룹도 그대로 쓰기로 돌아온다 — 먼저 하트비트를 보낸 dc1 호스트가 아직 하트비트
// 전인 같은 DC 호스트를 대체하지 않는다(돌아온 노드는 NodeTimeout 동안 대체 후보가 아니다).
func TestWholeDCDownLeavesGroupsDegraded(t *testing.T) {
	c := newDCCluster(t, threeDCs(), Config{DesiredGroups: 4, ECProfiles: dcProfiles, ReplaceAfter: time.Minute})
	before := map[uint32][]string{}
	for _, g := range c.s.Map().Groups {
		for _, m := range g.Members {
			before[g.ID] = append(before[g.ID], m.NodeID)
		}
	}
	for i := 1; i <= 5; i++ {
		c.down[fmt.Sprintf("dn%d", i)] = true
	}
	c.pass(30 * time.Second)
	for _, size := range []int64{0, 2 << 20, 8 << 20} {
		if _, err := c.s.Assign(size); !errors.Is(err, ErrNoWritableGroup) {
			t.Fatalf("대체 전에는 쓸 그룹이 없다(모든 그룹이 dc1 에 걸쳐 있다): %v", err)
		}
	}
	c.pass(5 * time.Minute)
	for _, g := range c.s.Map().Groups {
		if g.DCViolation {
			t.Fatalf("상한을 넘겼다 %+v", g)
		}
		if g.Scheme == SchemeReplica {
			if g.DCs["dc1"] != 0 || !strings.Contains(g.Degraded, "재복제 중") {
				t.Fatalf("복제 그룹의 dc1 자리는 남은 DC 가 받는다(상한 2) %+v", g)
			}
			continue
		}
		for i, m := range g.Members {
			if m.NodeID != before[g.ID][i] {
				t.Fatalf("소거 코드 그룹을 다른 DC 로 대체했다(상한을 넘긴다) %+v", g)
			}
		}
		if g.Writable || !strings.Contains(g.Degraded, "대체 후보 없음") {
			t.Fatalf("그룹 %+v", g)
		}
	}
	// 경고는 자리마다 한 번(조정마다 되풀이하지 않는다): 소거 코드 그룹의 dc1 자리 = 4+2 의 2 + 8+4 의 4
	if n := c.warns.count("대체할 노드가 없다"); n != 2+4 {
		t.Fatalf("경고 %d번", n)
	}
	c.syncAll()
	for _, size := range []int64{0, 2 << 20, 8 << 20} {
		a, err := c.s.Assign(size)
		if err != nil || a.Scheme != SchemeReplica {
			t.Fatalf("재복제가 끝나면 %d 바이트도 복제 그룹으로 폴백한다: %v %v", size, a, err)
		}
	}
	for i := 1; i <= 5; i++ {
		delete(c.down, fmt.Sprintf("dn%d", i))
	}
	c.pass(5 * time.Second)
	for _, g := range c.s.Map().Groups {
		if !g.Writable || g.Degraded != "" {
			t.Fatalf("DC 가 돌아오면 쓰기로 돌아온다 %+v", g)
		}
	}
}

// 재균형이 받는 노드: 그룹의 다른 구성원과 호스트가 다르고, 받아도 DC 상한을 넘지 않는다. 4+2 를 DC 3개(각 3노드)에
// 2/2/2 로 두면 dc1 의 자리는 dc1 의 남은 노드만 받는다.
func TestMoveTargetsRespectDCCap(t *testing.T) {
	var nodes [][2]string
	for i := 1; i <= 9; i++ {
		nodes = append(nodes, [2]string{fmt.Sprintf("dn%d", i), fmt.Sprintf("dc%d", (i-1)/3+1)})
	}
	c := newRebalanceCluster(t, nodes, Config{Rebalance: true}, []string{"dn1", "dn2", "dn4", "dn5", "dn7", "dn8"})
	g := c.s.groups[1]
	for pos, want := range map[int]string{0: "dn3", 2: "dn6", 4: "dn9"} {
		got := c.s.moveTargets(g, pos)
		if len(got) != 1 || got[0].ID != want {
			t.Fatalf("자리 %d 를 받을 수 있는 건 같은 DC 의 %s 뿐: %v", pos, want, nodeIDs(got))
		}
	}
}

// 몰린 노드가 있어도 재균형은 DC 상한을 넘기지 않고, 수렴한 뒤에는 더 옮기지 않는다(흔들림 없음).
func TestRebalanceKeepsDCCap(t *testing.T) {
	var nodes [][2]string
	for i := 1; i <= 9; i++ {
		nodes = append(nodes, [2]string{fmt.Sprintf("dn%d", i), fmt.Sprintf("dc%d", (i-1)/3+1)})
	}
	starts := &startCounter{}
	// dn1 이 그룹 넷에 든다: M = 6 + 9 = 15, N = 9, ⌈M/N⌉ = 2 → dn1 과적
	c := newRebalanceCluster(t, nodes, Config{Rebalance: true, DesiredGroups: 3, Log: slog.New(starts)},
		[]string{"dn1", "dn2", "dn4", "dn5", "dn7", "dn8"},
		[]string{"dn1", "dn4", "dn7"}, []string{"dn1", "dn5", "dn8"}, []string{"dn1", "dn6", "dn9"})
	for i := 0; i < 20; i++ {
		c.step(time.Minute)
		for _, g := range c.s.Map().Groups {
			if g.DCViolation {
				t.Fatalf("재균형이 DC 상한을 넘겼다 %+v", g)
			}
		}
	}
	b := c.s.Map().Balance
	if b.Excess != 0 || len(c.movingGroups()) != 0 {
		t.Fatalf("수렴하지 않았다 %+v", b)
	}
	moved := starts.n.Load()
	for i := 0; i < 5; i++ {
		c.step(time.Minute)
	}
	if starts.n.Load() != moved {
		t.Fatalf("수렴한 뒤에도 옮겼다 %d → %d", moved, starts.n.Load())
	}
}

// 3-8 전 placement.db 의 nodes 표(zone 열)는 dc·host 로 바뀐다. 옛 zone 은 DC 가 된다.
func TestNodeZoneColumnMigratesToDC(t *testing.T) {
	dir := t.TempDir()
	db, _ := sql.Open("sqlite", "file:"+filepath.Join(dir, "placement.db"))
	if _, err := db.Exec(`CREATE TABLE nodes (id TEXT PRIMARY KEY, url TEXT NOT NULL, zone TEXT NOT NULL,
		  capacity INTEGER NOT NULL, free INTEGER NOT NULL, last_seen INTEGER NOT NULL, groups_json TEXT NOT NULL);
		INSERT INTO nodes VALUES ('dn1', 'http://dn1', 'a', 10, 5, 0, '{}'), ('dn2', 'http://dn2', 'b', 10, 5, 0, '{}');`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	s := open(t, dir, clock, Config{DesiredGroups: 1})
	if s.nodes["dn1"].DC != "a" || s.nodes["dn1"].Host != "dn1" || s.nodes["dn2"].DC != "b" {
		t.Fatalf("%+v %+v", s.nodes["dn1"], s.nodes["dn2"])
	}
	beat(t, s, "dn1", "dc1", nil)
	s.Close()
	again := open(t, dir, clock, Config{DesiredGroups: 1})
	if again.nodes["dn1"].DC != "dc1" {
		t.Fatalf("%+v", again.nodes["dn1"])
	}
}

func firstKey(m map[uint32]int) uint32 {
	for k := range m {
		return k
	}
	return 0
}

func nodeIDs(ns []*Node) []string {
	var out []string
	for _, n := range ns {
		out = append(out, n.ID)
	}
	return out
}
