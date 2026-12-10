package placement

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// 3-4: 그룹마다 부호(k+m)를 고른다 — 4+2 그룹과 8+4 그룹을 함께 둔다(spec 6.2절).

func fourteenZones() [][2]string {
	var out [][2]string
	for i := 0; i < 14; i++ {
		out = append(out, [2]string{fmt.Sprintf("dn%d", i+1), string(rune('a' + i))})
	}
	return out
}

var wideProfiles = []ECProfile{{Code: Code{K: 8, M: 4}, Groups: 1}, {Code: Code{K: 4, M: 2}, Groups: 1}} // 순서를 일부러 뒤집었다

func wideCluster(t *testing.T, cfg Config) (*Service, *fakeClock, string) {
	t.Helper()
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	dir := t.TempDir()
	cfg.StartupGrace = time.Second
	s := open(t, dir, clock, cfg)
	for _, n := range fourteenZones() {
		beat(t, s, n[0], n[1], nil)
	}
	clock.advance(2 * time.Second)
	for _, n := range fourteenZones() {
		beat(t, s, n[0], n[1], nil)
	}
	return s, clock, dir
}

func ecGroupOf(t *testing.T, s *Service, k, m int) GroupView {
	t.Helper()
	for _, g := range s.Map().Groups {
		if g.Scheme == SchemeEC && g.DataShards == k && g.ParityShards == m {
			return g
		}
	}
	t.Fatalf("%d+%d 그룹이 없다: %+v", k, m, s.Map().Groups)
	return GroupView{}
}

func TestParseECProfiles(t *testing.T) {
	got, err := ParseECProfiles(" 4+2:1, 8+4:2 ")
	if err != nil || len(got) != 2 || got[0] != (ECProfile{Code{4, 2}, 1}) || got[1] != (ECProfile{Code{8, 4}, 2}) {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := ParseECProfiles(""); err != nil || len(got) != 0 {
		t.Fatalf("빈 설정 %+v %v", got, err)
	}
	if got, _ := ParseECProfiles("6+3"); len(got) != 1 || got[0].Groups != 1 {
		t.Fatalf("그룹 수를 빼면 1: %+v", got)
	}
	for _, bad := range []string{"4+2:x", "4:1", "0+2:1", "4+0:1", "30+3:1", "4+2:1,4+2:1", "4+2:-1"} {
		if _, err := ParseECProfiles(bad); err == nil {
			t.Fatalf("%q 를 받아들였다", bad)
		}
	}
}

func TestCreatesGroupsPerCodeAcrossDistinctDCs(t *testing.T) {
	s, _, _ := wideCluster(t, Config{DesiredGroups: 4, ECProfiles: wideProfiles})
	replicas := 0
	for _, g := range s.Map().Groups {
		if g.Scheme == SchemeReplica {
			replicas++
			if g.DataShards != 0 || g.ParityShards != 0 {
				t.Fatalf("복제 그룹에 부호가 있다 %+v", g)
			}
		}
	}
	if replicas != 4 || len(s.Map().Groups) != 6 {
		t.Fatalf("그룹 %+v", s.Map().Groups)
	}
	for _, code := range []Code{{4, 2}, {8, 4}} {
		g := ecGroupOf(t, s, code.K, code.M)
		zones := map[string]bool{}
		for _, m := range g.Members {
			zones[s.nodes[m.NodeID].DC] = true
		}
		if len(g.Members) != code.K+code.M || len(zones) != code.K+code.M || !g.Writable {
			t.Fatalf("%s 그룹은 서로 다른 DC 의 노드 %d 개여야 한다(DC 가 넉넉하면 고르게): %+v", code, code.K+code.M, g)
		}
	}
}

func TestAssignPicksCodeBySizeAndFallsBack(t *testing.T) {
	s, clock, _ := wideCluster(t, Config{DesiredGroups: 4, ECProfiles: wideProfiles, ECMinSize: 1 << 20, ECWideMinSize: 4 << 20})
	narrow, wide := ecGroupOf(t, s, 4, 2), ecGroupOf(t, s, 8, 4)
	cases := []struct {
		size  int64
		group uint32
		code  Code
	}{
		{1<<20 - 1, 0, Code{}},
		{1 << 20, narrow.ID, Code{4, 2}},
		{4<<20 - 1, narrow.ID, Code{4, 2}},
		{4 << 20, wide.ID, Code{8, 4}},
		{8 << 20, wide.ID, Code{8, 4}},
	}
	for _, c := range cases {
		a, err := s.Assign(c.size)
		if err != nil {
			t.Fatal(err)
		}
		if c.group == 0 {
			if a.Scheme != SchemeReplica || len(a.Replicas) != 2 {
				t.Fatalf("%d 바이트는 복제여야 한다: %v", c.size, a)
			}
			continue
		}
		if a.Group != c.group || a.Code != c.code || len(a.Members) != c.code.K+c.code.M || a.Primary != a.Members[0] {
			t.Fatalf("%d 바이트: %v", c.size, a)
		}
	}

	// 8+4 그룹에만 있는 노드가 의심받으면 큰 blob 은 4+2 로, 4+2 구성원까지 의심받으면 복제로 간다
	inNarrow := map[string]bool{}
	for _, m := range narrow.Members {
		inNarrow[m.URL] = true
	}
	var wideOnly string
	for _, m := range wide.Members {
		if !inNarrow[m.URL] {
			wideOnly = m.URL
		}
	}
	clock.advance(time.Second)
	s.Suspect(wideOnly)
	if a, _ := s.Assign(8 << 20); a.Group != narrow.ID || a.Code != (Code{4, 2}) {
		t.Fatalf("8+4 를 쓸 수 없으면 4+2: %v", a)
	}
	inWide := map[string]bool{}
	for _, m := range wide.Members {
		inWide[m.URL] = true
	}
	narrowOnly := ""
	for _, m := range narrow.Members {
		if !inWide[m.URL] {
			narrowOnly = m.URL
		}
	}
	if narrowOnly == "" {
		t.Fatalf("4+2 그룹이 8+4 그룹 안에 다 들었다 — 묶음이 퍼지지 않았다 %+v %+v", narrow, wide)
	}
	s.Suspect(narrowOnly)
	if a, _ := s.Assign(8 << 20); a.Scheme != SchemeReplica {
		t.Fatalf("소거 코드 그룹이 모두 안 되면 복제: %v", a)
	}
	// 작은 소거 코드 blob 도 4+2 가 안 되면 8+4 로 간다(그것도 안 되면 복제)
	for _, n := range fourteenZones() {
		if "http://"+n[0] != narrowOnly {
			beat(t, s, n[0], n[1], nil) // wideOnly 의 의심을 푼다
		}
	}
	if a, _ := s.Assign(2 << 20); a.Group != wide.ID {
		t.Fatalf("4+2 를 쓸 수 없으면 작은 소거 코드 blob 도 8+4: %v", a)
	}
}

func TestAssignWithSingleProfileUsesItForAllECSizes(t *testing.T) {
	s, _, _ := wideCluster(t, Config{DesiredGroups: 2, ECProfiles: []ECProfile{{Code: DefaultCode, Groups: 1}}})
	if a, _ := s.Assign(64 << 20); a.Code != DefaultCode {
		t.Fatalf("부호가 하나면 큰 blob 도 그 부호: %v", a)
	}
}

// 14 노드면 8+4 그룹(12 노드) 밖에 노드가 둘 남는다 — 구성원 하나를 잃으면 그 중 하나가 대체 구성원이 되어
// 자기 조각을 재구성한다. 4+2 그룹도 마찬가지로 대체된다.
func TestWideGroupMemberIsReplacedByASpareDC(t *testing.T) {
	s, clock, _ := wideCluster(t, Config{DesiredGroups: 4, ECProfiles: wideProfiles, ReplaceAfter: time.Minute})
	wide := ecGroupOf(t, s, 8, 4)
	narrow := ecGroupOf(t, s, 4, 2)
	// 두 그룹 모두에 든 노드를 잃는다
	inNarrow := map[string]int{}
	for i, m := range narrow.Members {
		inNarrow[m.NodeID] = i
	}
	lostPosition, narrowPosition := -1, -1
	for i, m := range wide.Members {
		if p, ok := inNarrow[m.NodeID]; ok {
			lostPosition, narrowPosition = i, p
			break
		}
	}
	lost := wide.Members[lostPosition].NodeID
	passBeating(clock, 2*time.Minute, func() {
		for _, n := range fourteenZones() {
			if n[0] != lost {
				beat(t, s, n[0], n[1], nil)
			}
		}
	})
	for _, check := range []struct {
		before   GroupView
		position int
	}{{wide, lostPosition}, {narrow, narrowPosition}} {
		after := ecGroupOf(t, s, check.before.DataShards, check.before.ParityShards)
		if after.ID != check.before.ID {
			t.Fatalf("그룹이 바뀌었다")
		}
		replacement := after.Members[check.position]
		if replacement.NodeID == lost || replacement.State != Syncing {
			t.Fatalf("%d+%d 그룹의 잃은 구성원이 대체되지 않았다 %+v", after.DataShards, after.ParityShards, after)
		}
		zones := map[string]bool{}
		for _, m := range after.Members {
			zones[s.nodes[m.NodeID].DC] = true
		}
		if len(zones) != len(after.Members) {
			t.Fatalf("대체 구성원이 다른 구성원과 DC 가 겹친다(DC 마다 노드 하나라 고르게 퍼져야 한다) %+v", after)
		}
		r := reply(t, s, replacement.NodeID, s.nodes[replacement.NodeID].DC, nil)
		var in *SyncInstruction
		for i := range r.Sync {
			if r.Sync[i].Group == after.ID {
				in = &r.Sync[i]
			}
		}
		k, m := after.DataShards, after.ParityShards
		if in == nil || in.Scheme != SchemeEC || in.DataShards != k || in.ParityShards != m || in.Shard != check.position ||
			len(in.Members) != k+m || in.Members[check.position] != "http://"+replacement.NodeID {
			t.Fatalf("%d+%d 재구성 지시 %+v", k, m, r.Sync)
		}
	}
}

func TestGroupCodePersistsAndOldECGroupsAreFourPlusTwo(t *testing.T) {
	_, _, dir := wideCluster(t, Config{DesiredGroups: 4, ECProfiles: wideProfiles})
	clock := &fakeClock{now: time.Unix(2_000_000, 0)}
	again := open(t, dir, clock, Config{DesiredGroups: 4, ECProfiles: wideProfiles})
	ecGroupOf(t, again, 8, 4)
	ecGroupOf(t, again, 4, 2)

	// 3-3 의 placement.db: scheme 열은 있지만 부호 열이 없다
	old := t.TempDir()
	db, _ := sql.Open("sqlite", "file:"+filepath.Join(old, "placement.db"))
	db.Exec(`CREATE TABLE groups (id INTEGER PRIMARY KEY, created_at INTEGER NOT NULL, scheme TEXT NOT NULL DEFAULT 'replica');
		CREATE TABLE members (group_id INTEGER NOT NULL, position INTEGER NOT NULL, node_id TEXT NOT NULL, state TEXT NOT NULL,
		  PRIMARY KEY (group_id, position));
		INSERT INTO groups VALUES (1, 0, 'replica'), (2, 0, 'ec');
		INSERT INTO members VALUES (1,0,'dn1','in_sync'),(1,1,'dn2','in_sync'),(1,2,'dn3','in_sync'),
		  (2,0,'dn1','in_sync'),(2,1,'dn2','in_sync'),(2,2,'dn3','in_sync'),(2,3,'dn4','in_sync'),(2,4,'dn5','in_sync'),(2,5,'dn6','in_sync');`)
	db.Close()
	s := open(t, old, clock, Config{DesiredGroups: 1, ECProfiles: []ECProfile{{Code: DefaultCode, Groups: 1}}})
	groups := s.Map().Groups
	if len(groups) != 2 || groups[0].DataShards != 0 || groups[1].DataShards != 4 || groups[1].ParityShards != 2 {
		t.Fatalf("%+v", groups)
	}
}
