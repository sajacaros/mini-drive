package placement

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time          { return c.now }
func (c *fakeClock) advance(d time.Duration) { c.now = c.now.Add(d) }

func open(t *testing.T, dir string, clock *fakeClock, cfg Config) *Service {
	t.Helper()
	cfg.Now = clock.Now
	s, err := Open(filepath.Join(dir, "placement.db"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func beat(t *testing.T, s *Service, id, zone string, groups map[uint32]int) {
	t.Helper()
	if _, err := s.Heartbeat(HeartbeatReport{ID: id, URL: "http://" + id, Zone: zone, FreeBytes: 100, Groups: groups}); err != nil {
		t.Fatal(err)
	}
}

func TestCreatesGroupsAcrossZonesWithRotatingPrimaries(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	s := open(t, t.TempDir(), clock, Config{StartupGrace: 10 * time.Second})
	for _, n := range [][2]string{{"dn1", "a"}, {"dn2", "b"}, {"dn3", "c"}} {
		beat(t, s, n[0], n[1], nil)
	}
	if len(s.Map().Groups) != 0 {
		t.Fatal("기동 유예 중에 그룹을 만들었다")
	}
	clock.advance(11 * time.Second)
	for _, n := range [][2]string{{"dn1", "a"}, {"dn2", "b"}, {"dn3", "c"}} {
		beat(t, s, n[0], n[1], nil)
	}
	groups := s.Map().Groups
	if len(groups) != 3 {
		t.Fatalf("그룹 %d개", len(groups))
	}
	primaries := map[string]bool{}
	for _, g := range groups {
		if !g.Writable || len(g.Members) != 3 {
			t.Fatalf("그룹 %+v", g)
		}
		zones := map[string]bool{}
		for _, m := range g.Members {
			zones[m.URL] = true
		}
		if len(zones) != 3 {
			t.Fatalf("구성원이 겹친다 %+v", g)
		}
		primaries[g.Members[0].NodeID] = true
	}
	if len(primaries) != 3 {
		t.Fatalf("주 노드가 돌지 않는다 %v", primaries)
	}
	seen := map[uint32]bool{}
	for i := 0; i < 6; i++ {
		a, err := s.Assign(0)
		if err != nil || len(a.Replicas) != 2 {
			t.Fatalf("%+v %v", a, err)
		}
		seen[a.Group] = true
	}
	if len(seen) != 3 {
		t.Fatalf("배정이 그룹을 돌지 않는다 %v", seen)
	}
}

func TestDownNodeMakesItsGroupsUnwritable(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	s := open(t, t.TempDir(), clock, Config{DesiredGroups: 1, NodeTimeout: 30 * time.Second})
	for _, n := range [][2]string{{"dn1", "a"}, {"dn2", "b"}, {"dn3", "c"}} {
		beat(t, s, n[0], n[1], nil)
	}
	if _, err := s.Assign(0); err != nil {
		t.Fatal(err)
	}
	clock.advance(31 * time.Second)
	beat(t, s, "dn1", "a", nil)
	beat(t, s, "dn2", "b", nil) // dn3 는 조용하다
	if _, err := s.Assign(0); !errors.Is(err, ErrNoWritableGroup) {
		t.Fatalf("다운 노드가 든 그룹에 배정했다: %v", err)
	}
	g := s.Map().Groups[0]
	if g.Members[2].Up || g.Writable {
		t.Fatalf("%+v", g)
	}
}

func TestAdoptsGroupReportedByExistingNode(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	s := open(t, t.TempDir(), clock, Config{StartupGrace: time.Minute})
	beat(t, s, "dn2", "b", nil)
	beat(t, s, "dn3", "c", nil)
	beat(t, s, "legacy", "a", map[uint32]int{1: 42}) // 3차 전 단일 노드 데이터

	cm := s.Map()
	if len(cm.Groups) != 1 || cm.Groups[0].ID != 1 {
		t.Fatalf("그룹 1 을 받아들이지 않았다 %+v", cm.Groups)
	}
	g := cm.Groups[0]
	if g.Members[0].NodeID != "legacy" || g.Members[0].State != InSync || g.Writable {
		t.Fatalf("%+v", g)
	}
	for _, m := range g.Members[1:] {
		if m.State != Syncing {
			t.Fatalf("새 구성원은 채워야 한다 %+v", m)
		}
	}
	clock.advance(2 * time.Minute)
	beat(t, s, "dn2", "b", nil)
	beat(t, s, "dn3", "c", nil)
	beat(t, s, "legacy", "a", map[uint32]int{1: 42})
	if ids := s.Map().Groups; len(ids) != 3 || ids[1].ID != 2 {
		t.Fatalf("새 그룹 id 는 기존 그룹과 겹치면 안 된다 %+v", ids)
	}
}

func TestZonesFallbackAndPersistence(t *testing.T) {
	dir := t.TempDir()
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	s := open(t, dir, clock, Config{DesiredGroups: 1})
	beat(t, s, "dn1", "a", nil)
	beat(t, s, "dn2", "a", nil)
	beat(t, s, "dn3", "b", nil)
	if g := s.Map().Groups; len(g) != 1 || len(g[0].Members) != 3 {
		t.Fatalf("zone 이 모자라도 노드가 있으면 그룹을 만든다 %+v", g)
	}
	s.Close()
	s2 := open(t, dir, clock, Config{DesiredGroups: 1})
	if g := s2.Map().Groups; len(g) != 1 || len(g[0].Members) != 3 || !g[0].Writable {
		t.Fatalf("재기동 후 맵 %+v", g)
	}
}

func TestSuspectedNodeLeavesWriteRotationUntilNextHeartbeat(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	s := open(t, t.TempDir(), clock, Config{DesiredGroups: 1})
	for _, n := range [][2]string{{"dn1", "a"}, {"dn2", "b"}, {"dn3", "c"}} {
		beat(t, s, n[0], n[1], nil)
	}
	clock.advance(time.Second)
	if !s.Suspect("http://dn2") || s.Suspect("http://unknown") {
		t.Fatal("알려진 주소만 의심한다")
	}
	if _, err := s.Assign(0); !errors.Is(err, ErrNoWritableGroup) {
		t.Fatalf("의심받는 노드가 든 그룹에 배정했다: %v", err)
	}
	if m := s.Map().Groups[0].Members; !m[1].Suspect || !m[1].Up {
		t.Fatalf("%+v", m)
	}
	clock.advance(time.Second)
	beat(t, s, "dn2", "b", nil) // 살아 있었다 — 하트비트가 의심을 지운다
	if _, err := s.Assign(0); err != nil {
		t.Fatalf("하트비트 뒤에도 배정하지 않는다: %v", err)
	}
}
