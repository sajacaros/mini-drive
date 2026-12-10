package placement

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// startCounter 는 "계획된 대체 시작" 로그를 센다(옮기기 횟수).
type startCounter struct{ n atomic.Int32 }

func (h *startCounter) Enabled(context.Context, slog.Level) bool { return true }
func (h *startCounter) Handle(_ context.Context, r slog.Record) error {
	if strings.Contains(r.Message, "계획된 대체 시작") {
		h.n.Add(1)
	}
	return nil
}
func (h *startCounter) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *startCounter) WithGroup(string) slog.Handler      { return h }

// 3-6: 그룹 쏠림 재균형 = 계획된 대체(spec 9절).

var sixZones6 = [][2]string{{"dn1", "a"}, {"dn2", "b"}, {"dn3", "c"}, {"dn4", "d"}, {"dn5", "e"}, {"dn6", "f"}}

// rebalanceCluster 는 노드들을 띄우고 그룹을 손으로 만든 클러스터다. 노드는 자기가 구성원인 그룹의 blob 을 갖고 있다고
// 보고한다(holdings). 재균형 주기·기다림은 1분.
type rebalanceCluster struct {
	t        *testing.T
	s        *Service
	clock    *fakeClock
	dir      string
	zones    map[string]string
	down     map[string]bool
	holdings map[string]map[uint32]int
}

func newRebalanceCluster(t *testing.T, nodes [][2]string, cfg Config, groups ...[]string) *rebalanceCluster {
	t.Helper()
	c := &rebalanceCluster{t: t, clock: &fakeClock{now: time.Unix(1_000_000, 0)}, dir: t.TempDir(),
		zones: map[string]string{}, down: map[string]bool{}, holdings: map[string]map[uint32]int{}}
	cfg.StartupGrace = time.Second
	cfg.ReplaceAfter = 10 * time.Minute
	cfg.RebalanceInterval = time.Minute
	cfg.RebalanceDrain = time.Minute
	if cfg.DesiredGroups == 0 {
		cfg.DesiredGroups = len(groups)
	}
	c.s = open(t, c.dir, c.clock, cfg)
	for _, n := range nodes {
		c.zones[n[0]] = n[1]
		c.holdings[n[0]] = map[uint32]int{}
		beat(t, c.s, n[0], n[1], nil)
	}
	// 기동 유예 안에 그룹을 손으로 만든다(유예가 끝나도 그룹 수가 차 있어 더 만들지 않는다)
	for i, members := range groups {
		kind := groupKind{Scheme: SchemeReplica}
		if len(members) != 3 {
			kind = groupKind{Scheme: SchemeEC, Code: Code{K: len(members) * 2 / 3, M: len(members) / 3}}
		}
		var ns []*Node
		for _, id := range members {
			ns = append(ns, c.s.nodes[id])
			c.holdings[id][uint32(i+1)] = 5
		}
		c.clock.advance(time.Millisecond) // 만든 순서 = 오래된 순서
		if err := c.s.createGroup(uint32(i+1), kind, ns, nil); err != nil {
			t.Fatal(err)
		}
	}
	c.clock.advance(2 * time.Second)
	return c
}

// beatAll 은 내려가지 않은 모든 노드의 하트비트를 보내고 응답을 모은다. synced 는 노드별 재복제 완료 보고.
func (c *rebalanceCluster) beatAll(synced map[string][]uint32) map[string]HeartbeatReply {
	c.t.Helper()
	out := map[string]HeartbeatReply{}
	for id, zone := range c.zones {
		if c.down[id] {
			continue
		}
		out[id] = reply(c.t, c.s, id, zone, copyCounts(c.holdings[id]), synced[id]...)
	}
	return out
}

func copyCounts(m map[uint32]int) map[uint32]int {
	out := map[uint32]int{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// pass 는 시간을 d 만큼 보내며 5초마다 하트비트를 보낸다(지시는 따르지 않는다). 하트비트 없이 시간만 보내면
// 노드가 다운(15s)으로 보인다.
func (c *rebalanceCluster) pass(d time.Duration) {
	c.t.Helper()
	for d > 0 {
		x := min(d, 5*time.Second)
		c.clock.advance(x)
		c.beatAll(nil)
		d -= x
	}
}

// step 은 시간을 d 만큼 보내고(pass), 하트비트 한 바퀴를 돌리며 지시를 따른다: 복사 지시를 받은 노드는 바로 다 채우고
// (다음 하트비트에 완료 보고), 지우라는 그룹은 지운다. 받은 지시를 돌려준다.
func (c *rebalanceCluster) step(d time.Duration) map[string]HeartbeatReply {
	c.t.Helper()
	c.pass(d)
	replies := c.beatAll(nil)
	synced := map[string][]uint32{}
	for id, r := range replies {
		for _, g := range r.DropGroups {
			delete(c.holdings[id], g)
		}
		for _, in := range r.Sync {
			c.holdings[id][in.Group] = 5
			synced[id] = append(synced[id], in.Group)
		}
	}
	if len(synced) > 0 {
		c.beatAll(synced)
	}
	return replies
}

func (c *rebalanceCluster) movingGroups() []GroupView {
	var out []GroupView
	for _, g := range c.s.Map().Groups {
		if g.Moving != nil {
			out = append(out, g)
		}
	}
	return out
}

func groupOf(t *testing.T, s *Service, id uint32) GroupView {
	t.Helper()
	for _, g := range s.Map().Groups {
		if g.ID == id {
			return g
		}
	}
	t.Fatalf("그룹 %d 가 없다", id)
	return GroupView{}
}

// 정의: m(n), M, N, ⌈M/N⌉, 과적 초과분, 겹침(복제 그룹만). 노드가 줄면 기준선이 올라간다.
func TestAssessDefinitions(t *testing.T) {
	groups := []seatGroup{
		{id: 1, replica: true, nodes: []string{"dn1", "dn2", "dn3"}},
		{id: 2, replica: true, nodes: []string{"dn1", "dn2", "dn4"}},                       // 1 과 dn1·dn2 를 공유 → 겹침
		{id: 3, replica: true, nodes: []string{"dn1", "dn5", "dn6"}},                       // 1·2 와 dn1 하나만 공유 → 겹침 아님
		{id: 4, replica: false, nodes: []string{"dn1", "dn2", "dn3", "dn4", "dn5", "dn6"}}, // 소거 코드는 겹침을 세지 않는다
	}
	b := assess(groups, []string{"dn1", "dn2", "dn3", "dn4", "dn5", "dn6"})
	// M = 3+3+3+6 = 15, N = 6, ⌈15/6⌉ = 3. m: dn1=4, dn2=3, dn3=2, dn4=2, dn5=2, dn6=2
	if b.seats != 15 || b.nodes != 6 || b.ceil != 3 || b.max != 4 || b.excess != 1 {
		t.Fatalf("%+v", b)
	}
	if !b.overloaded("dn1") || b.overloaded("dn2") {
		t.Fatalf("과적 판정 %+v", b.m)
	}
	if len(b.overlaps) != 1 || b.overlaps[0] != [2]uint32{1, 2} || b.overlap != 1 {
		t.Fatalf("겹침 %v", b.overlaps)
	}
	// 노드가 하나 줄면(dn6 다운) N = 5, ⌈15/5⌉ = 3 그대로 — 내려간 노드의 자리는 M 에 남고 m 에는 없다
	b = assess(groups, []string{"dn1", "dn2", "dn3", "dn4", "dn5"})
	if b.nodes != 5 || b.ceil != 3 || b.excess != 1 {
		t.Fatalf("%+v", b)
	}
	// 둘이 줄면 N = 4, ⌈15/4⌉ = 4 — 기준선이 올라가 dn1 은 더는 과적이 아니다
	b = assess(groups, []string{"dn1", "dn2", "dn3", "dn4"})
	if b.ceil != 4 || b.excess != 0 || b.overloaded("dn1") {
		t.Fatalf("%+v", b)
	}
}

// 3-4 E2E 의 쏠림을 손으로 만든다: 복제 그룹 넷 중 셋이 dn1·dn2 를 공유. 재균형이 한 번에 하나씩 옮기며
// max m(n) ≤ ⌈M/N⌉, 겹침 0 에 이르고, 그 뒤로는 아무것도 옮기지 않는다(흔들림 없음).
func TestRebalanceConvergesOneMoveAtATime(t *testing.T) {
	starts := &startCounter{}
	c := newRebalanceCluster(t, sixZones6, Config{Rebalance: true, Log: slog.New(starts)},
		[]string{"dn1", "dn2", "dn3"}, []string{"dn1", "dn2", "dn3"}, []string{"dn1", "dn2", "dn4"},
		[]string{"dn4", "dn5", "dn6"})
	b := c.s.Map().Balance
	// 공유: (1,2)=3, (1,3)=2, (2,3)=2 → 겹침 초과분 2+1+1 = 4
	if b.Ceil != 2 || b.Max != 3 || b.Excess != 2 || len(b.Overlaps) != 3 || b.Overlap != 4 {
		t.Fatalf("시작 %+v", b)
	}

	c.step(time.Second)
	moving := c.movingGroups()
	if len(moving) != 1 || moving[0].ID != 1 {
		t.Fatalf("과적 노드를 가장 많이 포함한 그룹 중 오래된 것(1)부터 옮겨야 한다 %+v", moving)
	}
	mv := moving[0].Moving
	if mv.From != "dn1" && mv.From != "dn2" {
		t.Fatalf("과적 노드가 나가야 한다 %+v", mv)
	}
	if mv.To != "dn5" && mv.To != "dn6" {
		t.Fatalf("덜 쓰인 노드가 받아야 한다 %+v", mv)
	}
	// 옮기는 동안: 옛 노드는 그 자리에 동기화된 채 남고(읽기), 그룹은 쓰기에서 빠진다
	g := groupOf(t, c.s, 1)
	if g.Writable || g.Members[mv.Position].NodeID != mv.From || g.Members[mv.Position].State != InSync {
		t.Fatalf("옮기는 중인 그룹 %+v", g)
	}
	// 기다림(drain) 전에는 복사를 지시하지 않는다
	if r := reply(t, c.s, mv.To, c.zones[mv.To], nil); len(r.Sync) != 0 {
		t.Fatalf("기다림 전에 복사를 지시했다 %+v", r)
	}
	// 한 번에 하나: 주기가 지나도 다른 그룹을 옮기지 않는다
	c.pass(55 * time.Second)
	if len(c.movingGroups()) != 1 {
		t.Fatal("옮기는 중에 또 옮기기 시작했다")
	}
	c.pass(5 * time.Second)
	r := reply(t, c.s, mv.To, c.zones[mv.To], nil)
	if len(r.Sync) != 1 || !r.Sync[0].Move || r.Sync[0].Source != "http://"+mv.From || r.Sync[0].RateBytesPerSec != 32<<20 {
		t.Fatalf("복사 지시(출처 = 옛 노드) %+v", r)
	}
	// 다 채웠다고 알리면 자리를 넘기고, 옛 노드는 다음 하트비트에 그 그룹을 지우라는 지시를 받는다
	c.holdings[mv.To][1] = 5
	reply(t, c.s, mv.To, c.zones[mv.To], copyCounts(c.holdings[mv.To]), 1)
	g = groupOf(t, c.s, 1)
	if g.Moving != nil || g.Members[mv.Position].NodeID != mv.To || g.Members[mv.Position].State != InSync || !g.Writable {
		t.Fatalf("옮김 완료 %+v", g)
	}
	if !c.s.formerMembers[1][mv.From] {
		t.Fatalf("옛 노드가 옛 구성원이 아니다 %v", c.s.formerMembers)
	}
	if r := reply(t, c.s, mv.From, c.zones[mv.From], copyCounts(c.holdings[mv.From])); !containsGroup(r.DropGroups, 1) {
		t.Fatalf("옛 노드에게 그룹 1 을 지우라고 해야 한다 %+v", r)
	}
	delete(c.holdings[mv.From], 1)
	reply(t, c.s, mv.From, c.zones[mv.From], copyCounts(c.holdings[mv.From]))
	if c.s.formerMembers[1][mv.From] {
		t.Fatal("지운 뒤에도 옛 구성원 기록이 남았다")
	}

	// 끝까지 돌린다
	for i := 0; i < 40; i++ {
		c.step(time.Minute)
	}
	moves := int(starts.n.Load())
	b = c.s.Map().Balance
	if b.Max > b.Ceil || b.Excess != 0 || b.Overlap != 0 || len(c.movingGroups()) != 0 {
		t.Fatalf("수렴하지 않았다 %+v moving=%v", b, c.movingGroups())
	}
	// 과적 초과분 2 + 겹침 초과분 4 = 6 이 매번 1 이상 준다 → 많아야 6 번
	if moves > 6 {
		t.Fatalf("옮기기가 너무 많다 %d", moves)
	}
	t.Logf("옮기기 %d 번 → %+v", moves, b)
	// 수렴한 뒤에는 아무것도 옮기지 않는다
	for i := 0; i < 5; i++ {
		c.step(time.Minute)
	}
	if int(starts.n.Load()) != moves {
		t.Fatal("수렴한 뒤에 또 옮겼다(흔들림)")
	}
	// 모든 그룹의 구성원은 서로 다른 zone 이고, 노드는 자기 그룹의 blob 만 갖는다
	for _, g := range c.s.Map().Groups {
		zones := map[string]bool{}
		for _, m := range g.Members {
			if zones[c.zones[m.NodeID]] {
				t.Fatalf("그룹 %d zone 중복 %+v", g.ID, g.Members)
			}
			zones[c.zones[m.NodeID]] = true
		}
	}
	for id, h := range c.holdings {
		for g := range h {
			if !c.s.isMember(c.s.groups[g], id) {
				t.Fatalf("%s 가 구성원이 아닌 그룹 %d 를 갖고 있다", id, g)
			}
		}
	}
}

func containsGroup(gs []uint32, g uint32) bool {
	for _, x := range gs {
		if x == g {
			return true
		}
	}
	return false
}

// 고르게 퍼져 있으면(과적 없음, 겹침 없음) 옮기지 않는다. 쏠려 있어도 나아지는 옮기기가 없으면 옮기지 않는다.
func TestRebalanceOnlyWhenItImproves(t *testing.T) {
	c := newRebalanceCluster(t, sixZones6, Config{Rebalance: true},
		[]string{"dn1", "dn2", "dn3"}, []string{"dn4", "dn5", "dn6"}, []string{"dn1", "dn4", "dn5"})
	for i := 0; i < 3; i++ {
		c.step(time.Minute)
	}
	if len(c.movingGroups()) != 0 {
		t.Fatalf("고른 배치를 옮겼다 %+v", c.movingGroups())
	}

	// 노드 4개(zone 4개)에 복제 그룹 4개 = 4개 중 3개 조합 전부. M=12, N=4, ⌈M/N⌉=3, 모두 m=3 이라 과적은 없지만
	// 모든 쌍이 겹친다 — 그런데 어디로 옮겨도 새 구성원은 이미 그룹에 든 노드뿐이라 나아질 수 없다
	four := [][2]string{{"dn1", "a"}, {"dn2", "b"}, {"dn3", "c"}, {"dn4", "d"}}
	c = newRebalanceCluster(t, four, Config{Rebalance: true},
		[]string{"dn1", "dn2", "dn3"}, []string{"dn1", "dn2", "dn4"}, []string{"dn1", "dn3", "dn4"},
		[]string{"dn2", "dn3", "dn4"})
	if b := c.s.Map().Balance; b.Excess != 0 || len(b.Overlaps) != 6 || b.Overlap != 6 {
		t.Fatalf("%+v", b)
	}
	for i := 0; i < 3; i++ {
		c.step(time.Minute)
	}
	if len(c.movingGroups()) != 0 {
		t.Fatalf("나아지지 않는데 옮겼다 %+v", c.movingGroups())
	}

	// 덜 쓰인 노드가 있어도 받으면 그 DC 가 DC 상한(복제 2)을 넘는 자리는 받지 못한다
	twoDCs := [][2]string{{"dn1", "a"}, {"dn2", "a"}, {"dn3", "b"}, {"dn4", "a"}}
	c = newRebalanceCluster(t, twoDCs, Config{Rebalance: true},
		[]string{"dn1", "dn2", "dn3"}, []string{"dn1", "dn2", "dn3"})
	// M=6, N=4, ⌈6/4⌉=2, dn1·dn2·dn3 = 2(과적 아님), 세 노드를 다 공유해 겹침 초과분 2.
	// dn4 는 DC a — 이미 a 가 둘(dn1·dn2)이라 dn3(b) 자리를 받으면 a 가 셋이 된다. dn1·dn2 자리만 받을 수 있다
	c.step(time.Minute)
	moving := c.movingGroups()
	if len(moving) != 1 || moving[0].Moving.From == "dn3" || moving[0].Moving.To != "dn4" {
		t.Fatalf("DC 상한을 넘기지 않는 자리(dn1·dn2 의 자리)만 받을 수 있다 %+v", moving)
	}
}

// 쉬는 조건: 꺼져 있을 때, 잠깐 내려간 노드(대체 전)가 있을 때, 고장 대체(재복제)가 진행 중일 때.
func TestRebalancePauses(t *testing.T) {
	skewed := [][]string{{"dn1", "dn2", "dn3"}, {"dn1", "dn2", "dn3"}, {"dn1", "dn2", "dn4"}, {"dn4", "dn5", "dn6"}}

	c := newRebalanceCluster(t, sixZones6, Config{Rebalance: false}, skewed...)
	c.step(time.Minute)
	c.step(time.Minute)
	if len(c.movingGroups()) != 0 {
		t.Fatal("꺼져 있는데 옮겼다")
	}

	seven := append(append([][2]string{}, sixZones6...), [2]string{"dn7", "g"})
	c = newRebalanceCluster(t, seven, Config{Rebalance: true}, skewed...)
	c.down["dn7"] = true // 구성원이 아닌 노드라도 잠깐 내려가 있으면 쉰다 — 돌아오면 판단이 달라진다
	c.step(time.Minute)
	if len(c.movingGroups()) != 0 || c.s.Map().Balance.Paused == "" {
		t.Fatalf("잠깐 내려간 노드가 있는데 옮겼다 %+v", c.s.Map().Balance)
	}
	c.pass(10 * time.Minute) // ReplaceAfter 를 넘으면 그 노드는 없는 것으로 본다(구성원이 아니라 대체도 없다)
	c.step(time.Minute)
	if len(c.movingGroups()) != 1 {
		t.Fatalf("대체 기한이 지난 노드 때문에 계속 쉬었다 %+v", c.s.Map().Balance)
	}

	c = newRebalanceCluster(t, sixZones6, Config{Rebalance: true}, skewed...)
	// 그룹 4 의 dn5 가 고장 대체로 dn3 에서 채우는 중이다
	if err := c.s.setMember(c.s.groups[4], 1, Member{NodeID: "dn3", State: Syncing}); err != nil {
		t.Fatal(err)
	}
	c.pass(2 * time.Minute)
	if len(c.movingGroups()) != 0 {
		t.Fatal("고장 대체 중인데 옮겼다")
	}
}

// 옮기는 도중의 고장: 옮겨 받던 노드가 내려가면 그만두고(그룹은 바로 쓰기로), 옛 노드를 잃으면(대체 기한) 옮겨 받던
// 노드가 고장 대체 구성원이 된다. 옮기기는 재기동 뒤에도 이어진다.
func TestRebalanceMoveSurvivesFailuresAndRestart(t *testing.T) {
	skewed := [][]string{{"dn1", "dn2", "dn3"}, {"dn1", "dn2", "dn3"}, {"dn1", "dn2", "dn4"}, {"dn4", "dn5", "dn6"}}
	c := newRebalanceCluster(t, sixZones6, Config{Rebalance: true}, skewed...)
	c.step(time.Second)
	mv := *c.movingGroups()[0].Moving

	// 재기동: 옮기기가 placement.db 에 남아 있다
	c.s.Close()
	s2, err := Open(c.dir+"/placement.db", Config{Now: c.clock.Now, StartupGrace: time.Second, Rebalance: true,
		ReplaceAfter: 10 * time.Minute, RebalanceInterval: time.Minute, RebalanceDrain: time.Minute, DesiredGroups: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s2.Close() })
	c.s = s2
	c.pass(2 * time.Second)
	if m := c.movingGroups(); len(m) != 1 || *m[0].Moving != mv {
		t.Fatalf("재기동 뒤 옮기기를 잃었다 %+v", m)
	}

	// 옮겨 받던 노드가 내려간다 → 그만둔다. 그 노드가 받아 둔 사본은 돌아오면 지운다
	c.holdings[mv.To][1] = 3 // 일부 받음
	c.down[mv.To] = true
	c.pass(20 * time.Second)
	if len(c.movingGroups()) != 0 || !groupOf(t, c.s, 1).Writable {
		t.Fatalf("옮겨 받던 노드가 내려갔는데 그만두지 않았다 %+v", groupOf(t, c.s, 1))
	}
	c.down[mv.To] = false
	if r := reply(t, c.s, mv.To, c.zones[mv.To], copyCounts(c.holdings[mv.To])); !containsGroup(r.DropGroups, 1) {
		t.Fatalf("받다 만 사본을 지우라고 해야 한다 %+v", r)
	}
	delete(c.holdings[mv.To], 1)
	c.beatAll(nil)

	// 다시 옮기기 시작한 뒤 옛 노드를 잃는다 → 옮겨 받던 노드가 그 자리의 고장 대체(Syncing)가 된다
	c.step(time.Minute)
	m := c.movingGroups()
	if len(m) != 1 {
		t.Fatalf("다시 옮기지 않았다 %+v", c.s.Map().Balance)
	}
	mv = *m[0].Moving
	gid := m[0].ID
	c.down[mv.From] = true
	c.pass(11 * time.Minute)
	g := groupOf(t, c.s, gid)
	if g.Moving != nil || g.Members[mv.Position].NodeID != mv.To || g.Members[mv.Position].State != Syncing {
		t.Fatalf("옮겨 받던 노드가 대체 구성원이 되어야 한다 %+v", g)
	}
	if !c.s.formerMembers[gid][mv.From] {
		t.Fatal("잃은 옛 노드가 옛 구성원이 아니다")
	}
	r := reply(t, c.s, mv.To, c.zones[mv.To], nil)
	found := false
	for _, in := range r.Sync {
		if in.Group == gid {
			found = true
			if in.Move {
				t.Fatalf("평소 재복제 지시로 바뀌어야 한다 %+v", in)
			}
		}
	}
	if !found {
		t.Fatalf("그룹 %d 재복제 지시가 없다 %+v", gid, r)
	}
}

// 소거 코드 그룹의 옮기기 지시는 그 자리의 조각 번호와, 그 자리가 아직 옛 노드인 구성원 목록을 싣는다.
func TestRebalanceErasureMoveInstruction(t *testing.T) {
	var nodes [][2]string
	for i := 0; i < 8; i++ {
		nodes = append(nodes, [2]string{fmt.Sprintf("dn%d", i+1), string(rune('a' + i))})
	}
	// 4+2 그룹(가장 오래됨) + 복제 그룹 둘이 dn1 에 몰렸다. M = 6+6 = 12, N = 8, ⌈12/8⌉ = 2, m(dn1) = 3.
	// 세 그룹 모두 과적 노드 하나 → 오래된 4+2 그룹부터. dn1 의 자리(조각 0)를 zone 이 겹치지 않는 dn7·dn8 중 하나로
	c := newRebalanceCluster(t, nodes, Config{Rebalance: true, DesiredGroups: 2, ECProfiles: []ECProfile{{Code: DefaultCode, Groups: 1}}},
		[]string{"dn1", "dn2", "dn3", "dn4", "dn5", "dn6"}, []string{"dn1", "dn2", "dn7"}, []string{"dn1", "dn7", "dn8"})
	c.step(time.Second)
	m := c.movingGroups()
	if len(m) != 1 {
		t.Fatalf("%+v", c.s.Map().Balance)
	}
	mv := m[0].Moving
	c.pass(time.Minute)
	r := reply(t, c.s, mv.To, c.zones[mv.To], nil)
	if len(r.Sync) != 1 {
		t.Fatalf("%+v", r)
	}
	in := r.Sync[0]
	if m[0].Scheme != SchemeEC || mv.From != "dn1" || mv.Position != 0 {
		t.Fatalf("4+2 그룹의 dn1 자리를 옮겨야 한다 %+v", m[0])
	}
	if in.Scheme != SchemeEC || in.Shard != mv.Position || in.DataShards != 4 || in.ParityShards != 2 ||
		len(in.Members) != 6 || in.Members[mv.Position] != "http://"+mv.From || in.Source != "http://"+mv.From || !in.Move {
		t.Fatalf("소거 코드 옮기기 지시 %+v (move %+v)", in, mv)
	}
	t.Logf("첫 옮기기: 그룹 %d(%s) 자리 %d %s → %s", m[0].ID, m[0].Scheme, mv.Position, mv.From, mv.To)
}
