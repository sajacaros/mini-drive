package placement

import (
	"sort"
	"strings"
	"testing"
	"time"
)

// 같은 노드 묶음이 여러 복제 그룹에 되풀이되지 않는다 — 노드 6개 그룹 4개면 4개 모두 다른 묶음.
// 어떤 쌍도 두 그룹 넘게 함께 있지 않다(첫 두 그룹이 서로 겹치지 않으면, 셋째부터는 비둘기집 원리로 어떤 쌍이
// 되풀이될 수밖에 없다 — 한 번까지는 피할 수 없다).
func TestReplicaGroupsUseDistinctNodeSets(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	s := open(t, t.TempDir(), clock, Config{DesiredGroups: 4, ECProfiles: []ECProfile{{Code: DefaultCode, Groups: 1}}, StartupGrace: time.Second})
	for _, n := range sixZones {
		beat(t, s, n[0], n[1], nil)
	}
	clock.advance(2 * time.Second)
	for _, n := range sixZones {
		beat(t, s, n[0], n[1], nil)
	}
	sets := map[string]bool{}
	pairs := map[string]int{}
	for _, g := range s.Map().Groups {
		if g.Scheme != SchemeReplica {
			continue
		}
		var ids []string
		for _, m := range g.Members {
			ids = append(ids, m.NodeID)
		}
		sort.Strings(ids)
		sets[strings.Join(ids, ",")] = true
		for i := range ids {
			for _, other := range ids[i+1:] {
				pairs[ids[i]+"|"+other]++
			}
		}
	}
	if len(sets) != 4 {
		t.Fatalf("묶음이 되풀이된다 %v", sets)
	}
	for pair, n := range pairs {
		if n > 2 {
			t.Errorf("노드 쌍 %s 가 %d 개 그룹에 함께 있다", pair, n)
		}
	}
}
