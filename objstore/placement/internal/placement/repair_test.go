package placement

import (
	"testing"
	"time"
)

func reply(t *testing.T, s *Service, id, zone string, groups map[uint32]int, synced ...uint32) HeartbeatReply {
	t.Helper()
	r, err := s.Heartbeat(HeartbeatReport{ID: id, URL: "http://" + id, DC: zone, FreeBytes: 100, Groups: groups,
		SyncedGroups: synced})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// passBeating 은 시간을 d 만큼 보내며 5초마다 beatFn 을 부른다. 하트비트 없이 시간만 보내면 노드가 다운으로
// 보이고, 돌아온 노드는 NodeTimeout 동안 대체 후보가 아니다(withSettle).
func passBeating(clock *fakeClock, d time.Duration, beatFn func()) {
	for d > 0 {
		x := min(d, 5*time.Second)
		clock.advance(x)
		beatFn()
		d -= x
	}
}

func memberStates(s *Service, group uint32) map[string]string {
	out := map[string]string{}
	for _, g := range s.Map().Groups {
		if g.ID == group {
			for _, m := range g.Members {
				out[m.NodeID] = m.State
			}
		}
	}
	return out
}

func TestLostMemberIsReplacedAndResynced(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	s := open(t, t.TempDir(), clock, Config{DesiredGroups: 1, ReplaceAfter: time.Minute})
	// 4번째 노드는 그룹이 생긴 뒤에 붙는다 → 그룹은 dn1~dn3
	for _, n := range [][2]string{{"dn1", "a"}, {"dn2", "b"}, {"dn3", "c"}} {
		beat(t, s, n[0], n[1], nil)
	}
	beat(t, s, "dn4", "d", nil)
	if st := memberStates(s, 1); len(st) != 3 || st["dn4"] != "" {
		t.Fatalf("%v", st)
	}

	// dn3 가 사라진다. 다운 판정(15s)이 나도 ReplaceAfter(1m) 전에는 대체하지 않는다
	heartbeatAllBut := func(skip string) {
		for _, n := range [][2]string{{"dn1", "a"}, {"dn2", "b"}, {"dn3", "c"}, {"dn4", "d"}} {
			if n[0] != skip {
				beat(t, s, n[0], n[1], map[uint32]int{1: 5})
			}
		}
	}
	clock.advance(30 * time.Second)
	heartbeatAllBut("dn3")
	if st := memberStates(s, 1); st["dn3"] != InSync || st["dn4"] != "" {
		t.Fatalf("유예 중에 대체했다 %v", st)
	}

	passBeating(clock, time.Minute, func() { heartbeatAllBut("dn3") })
	if st := memberStates(s, 1); st["dn4"] != Syncing || st["dn3"] != "" {
		t.Fatalf("대체되지 않았다 %v", st)
	}
	if _, err := s.Assign(0); err == nil {
		t.Fatal("채우는 중인 그룹에 쓰기를 배정했다")
	}

	r := reply(t, s, "dn4", "d", nil)
	if len(r.Sync) != 1 || r.Sync[0].Group != 1 || (r.Sync[0].Source != "http://dn1" && r.Sync[0].Source != "http://dn2") {
		t.Fatalf("재복제 지시 %+v", r)
	}
	r = reply(t, s, "dn4", "d", map[uint32]int{1: 5}, 1)
	if len(r.Sync) != 0 || memberStates(s, 1)["dn4"] != InSync {
		t.Fatalf("동기화 완료 반영 %+v %v", r, memberStates(s, 1))
	}
	if a, err := s.Assign(0); err != nil || a.Group != 1 {
		t.Fatalf("다시 쓸 수 있어야 한다 %+v %v", a, err)
	}
}

func TestReturningNodeDropsGroupOnlyAfterGroupIsWhole(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	s := open(t, t.TempDir(), clock, Config{DesiredGroups: 1, ReplaceAfter: time.Minute})
	for _, n := range [][2]string{{"dn1", "a"}, {"dn2", "b"}, {"dn3", "c"}} {
		beat(t, s, n[0], n[1], nil)
	}
	beat(t, s, "dn4", "d", nil)
	passBeating(clock, 2*time.Minute, func() {
		for _, n := range [][2]string{{"dn1", "a"}, {"dn2", "b"}, {"dn4", "d"}} {
			beat(t, s, n[0], n[1], map[uint32]int{1: 5})
		}
	})
	// dn3 가 돌아왔다. 대체 노드(dn4)가 아직 채우는 중이라 dn3 의 사본은 지우지 않는다
	if r := reply(t, s, "dn3", "c", map[uint32]int{1: 5}); len(r.DropGroups) != 0 {
		t.Fatalf("그룹이 온전하기 전에 지우라고 했다 %+v", r)
	}
	reply(t, s, "dn4", "d", map[uint32]int{1: 5}, 1)
	if r := reply(t, s, "dn3", "c", map[uint32]int{1: 5}); len(r.DropGroups) != 1 || r.DropGroups[0] != 1 {
		t.Fatalf("옛 그룹을 지우라고 해야 한다 %+v", r)
	}
	// 다 지웠다고(0) 알리면 더는 지시하지 않고 기록도 잊는다
	if r := reply(t, s, "dn3", "c", map[uint32]int{}); len(r.DropGroups) != 0 {
		t.Fatalf("%+v", r)
	}
	if len(s.formerMembers[1]) != 0 {
		t.Fatalf("옛 구성원 기록이 남았다 %v", s.formerMembers)
	}
}

func TestAdoptedLegacyGroupBecomesWritableAfterResync(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	s := open(t, t.TempDir(), clock, Config{DesiredGroups: 1})
	beat(t, s, "dn2", "b", nil)
	beat(t, s, "dn3", "c", nil)
	beat(t, s, "legacy", "a", map[uint32]int{1: 42})

	for _, id := range []string{"dn2", "dn3"} {
		r := reply(t, s, id, map[string]string{"dn2": "b", "dn3": "c"}[id], nil)
		if len(r.Sync) != 1 || r.Sync[0].Source != "http://legacy" {
			t.Fatalf("%s 재복제 지시 %+v", id, r)
		}
	}
	reply(t, s, "dn2", "b", map[uint32]int{1: 42}, 1)
	if _, err := s.Assign(0); err == nil {
		t.Fatal("한 구성원이 아직 채우는 중인데 쓰기를 배정했다")
	}
	reply(t, s, "dn3", "c", map[uint32]int{1: 42}, 1)
	if a, err := s.Assign(0); err != nil || a.Group != 1 {
		t.Fatalf("%+v %v", a, err)
	}
}

func TestNoReplacementWithoutSpareNode(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	s := open(t, t.TempDir(), clock, Config{DesiredGroups: 1, ReplaceAfter: time.Minute})
	for _, n := range [][2]string{{"dn1", "a"}, {"dn2", "b"}, {"dn3", "c"}} {
		beat(t, s, n[0], n[1], nil)
	}
	clock.advance(2 * time.Minute)
	beat(t, s, "dn1", "a", nil)
	beat(t, s, "dn2", "b", nil)
	if st := memberStates(s, 1); st["dn3"] != InSync {
		t.Fatalf("대신할 노드가 없으면 그대로 둔다 %v", st)
	}
}
