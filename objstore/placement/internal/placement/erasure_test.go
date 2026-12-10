package placement

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

var sixZones = [][2]string{{"dn1", "a"}, {"dn2", "b"}, {"dn3", "c"}, {"dn4", "d"}, {"dn5", "e"}, {"dn6", "f"}}

func TestErasureGroupAndSizeBasedAssignment(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	// 실제 기동처럼 모든 노드가 알린 뒤에 그룹을 만든다(기동 유예). 유예 없이 노드가 하나씩 붙으면 먼저 붙은
	// 노드들로만 그룹이 만들어진다 — 그룹은 만들 때 정해지고, 나중에 붙은 노드는 새 그룹·대체로만 쓰인다.
	s := open(t, t.TempDir(), clock, Config{DesiredGroups: 2, ECProfiles: []ECProfile{{Code: DefaultCode, Groups: 1}}, ECMinSize: 1000, StartupGrace: time.Second})
	for _, n := range sixZones {
		beat(t, s, n[0], n[1], nil)
	}
	clock.advance(2 * time.Second)
	for _, n := range sixZones {
		beat(t, s, n[0], n[1], nil)
	}
	var ec *GroupView
	for _, g := range s.Map().Groups {
		if g.Scheme == SchemeEC {
			g := g
			ec = &g
		}
	}
	if ec == nil || len(ec.Members) != 6 || !ec.Writable {
		t.Fatalf("소거 코드 그룹 %+v", s.Map().Groups)
	}
	zones := map[string]bool{}
	for _, m := range ec.Members {
		zones[m.NodeID] = true
	}
	if len(zones) != 6 {
		t.Fatalf("구성원이 겹친다 %+v", ec)
	}

	small, _ := s.Assign(999)
	big, _ := s.Assign(1000)
	if small.Scheme != SchemeReplica || len(small.Replicas) != 2 {
		t.Fatalf("작은 blob %+v", small)
	}
	if big.Scheme != SchemeEC || big.Group != ec.ID || len(big.Members) != 6 || big.Primary != big.Members[0] {
		t.Fatalf("큰 blob %+v", big)
	}

	// 소거 코드 그룹 구성원 하나가 의심받으면 큰 blob 도 복제 그룹으로 간다(의심은 마지막 하트비트보다 뒤여야 한다)
	clock.advance(time.Second)
	s.Suspect(big.Members[3])
	if fallback, err := s.Assign(1 << 30); err != nil || fallback.Scheme != SchemeReplica {
		t.Fatalf("대체 배정 %+v %v", fallback, err)
	}
}

func TestErasureMemberReplacementCarriesShardAndMembers(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	s := open(t, t.TempDir(), clock, Config{DesiredGroups: 1, ECProfiles: []ECProfile{{Code: DefaultCode, Groups: 1}}, ReplaceAfter: time.Minute})
	for _, n := range sixZones {
		beat(t, s, n[0], n[1], nil)
	}
	beat(t, s, "dn7", "g", nil) // 예비
	var ecID uint32
	var lost string
	lostPosition := 2
	for _, g := range s.Map().Groups {
		if g.Scheme == SchemeEC {
			ecID, lost = g.ID, g.Members[lostPosition].NodeID
		}
	}
	passBeating(clock, 2*time.Minute, func() {
		for _, n := range append(sixZones, [2]string{"dn7", "g"}) {
			if n[0] != lost {
				beat(t, s, n[0], n[1], nil)
			}
		}
	})
	r := reply(t, s, "dn7", "g", nil)
	var in *SyncInstruction
	for i := range r.Sync {
		if r.Sync[i].Group == ecID {
			in = &r.Sync[i]
		}
	}
	if in == nil || in.Scheme != SchemeEC || in.Shard != lostPosition || len(in.Members) != 6 || in.Members[lostPosition] != "http://dn7" {
		t.Fatalf("소거 코드 재구성 지시 %+v", r.Sync)
	}
}

func TestLoadsPlacementDBFromBeforeErasureCoding(t *testing.T) {
	dir := t.TempDir()
	db, _ := sql.Open("sqlite", "file:"+filepath.Join(dir, "placement.db"))
	db.Exec(`CREATE TABLE groups (id INTEGER PRIMARY KEY, created_at INTEGER NOT NULL);
		CREATE TABLE members (group_id INTEGER NOT NULL, position INTEGER NOT NULL, node_id TEXT NOT NULL, state TEXT NOT NULL,
		  PRIMARY KEY (group_id, position));
		INSERT INTO groups VALUES (1, 0);
		INSERT INTO members VALUES (1,0,'dn1','in_sync'),(1,1,'dn2','in_sync'),(1,2,'dn3','in_sync');`)
	db.Close()
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	s := open(t, dir, clock, Config{DesiredGroups: 1})
	if g := s.Map().Groups; len(g) != 1 || g[0].Scheme != SchemeReplica || len(g[0].Members) != 3 {
		t.Fatalf("%+v", g)
	}
}
