package placement

import (
	"fmt"
	"sort"
	"time"
)

// 그룹 쏠림 재균형 = 계획된 대체(spec/objstore-design.md 9절).
//
// 정의(살아 있는 노드만 센다):
//
//	m(n) = 노드 n 이 구성원인 그룹 수(복제·소거 코드 모두), M = Σ 그룹 크기(구성원 자리 수), N = 살아 있는 노드 수
//	과적 노드 = m(n) > ⌈M/N⌉ — 자리 M 개를 노드 N 개에 아무리 고르게 나눠도 어떤 노드는 ⌈M/N⌉ 개를 갖는다(비둘기집).
//	           그보다 많으면 그 노드는 피할 수 있는 만큼 더 쥐고 있다.
//	겹침       = 노드를 2개 이상 공유하는 복제 그룹 쌍 — 그 두 노드를 함께 잃으면 두 그룹이 한꺼번에 사본 하나로 떨어진다.
//	           소거 코드 그룹은 넓어서(8+4 는 노드 14개 중 12개) 겹칠 수밖에 없어 세지 않는다.
//	           얼마나 겹쳤는지는 Σ max(0, 공유 노드 수 − 1) 로 센다(겹침 초과분) — 세 노드를 다 공유하는 두 그룹은 2,
//	           한 자리를 옮기면 1 로 준다(쌍의 수로만 세면 첫 옮기기가 나아진 것으로 보이지 않는다).
//	몰린 그룹 = 과적 노드를 구성원으로 갖거나, 겹침에 든 복제 그룹.
//
// 조치: 몰린 그룹의 한 자리를 덜 쓰인 노드로 옮긴다. 옛 노드는 옮기는 동안 동기화된 구성원으로 남아 읽기를 받고
// (보호 수준이 떨어지지 않는다), 새 노드는 옛 노드에서 자기 자리를 그대로 복사한다(소거 코드도 재구성하지 않는다).
// 다 채웠다는 보고가 오면 자리를 넘기고 옛 노드는 옛 구성원이 되어 하트비트 응답으로 그 그룹을 지운다(3-2 기제).
//
// 안전 규칙: 한 번에 하나, 쏠림이 실제로 줄 때만(과적 초과분·겹침 수가 늘지 않고 하나는 준다 — 늘 줄어드는 음 아닌
// 정수라 흔들리지 않는다), 잠깐 내려간 노드·고장 대체가 있으면 쉰다.

// Move 는 진행 중인 계획된 대체다: 그룹의 Position 자리를 From 에서 To 로 옮긴다.
type Move struct {
	Position  int
	From, To  string
	StartedAt time.Time
}

func (s *Service) loadMoves() error {
	rows, err := s.db.Query(`SELECT group_id, position, from_node, to_node, started_at FROM moves`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id uint32
		var mv Move
		var started int64
		if err := rows.Scan(&id, &mv.Position, &mv.From, &mv.To, &started); err != nil {
			return err
		}
		mv.StartedAt = time.UnixMilli(started)
		if g := s.groups[id]; g != nil {
			g.Move = &mv
		}
	}
	return rows.Err()
}

// balance 는 구성원 자리 배치의 쏠림 평가다.
type balance struct {
	seats, nodes int
	ceil         int // ⌈M/N⌉
	max          int // max m(n)
	excess       int // Σ max(0, m(n) − ⌈M/N⌉) — 과적 노드가 더 쥔 자리 수
	m            map[string]int
	overlaps     [][2]uint32 // 노드를 2개 이상 공유하는 복제 그룹 쌍
	overlap      int         // 겹침 초과분 Σ max(0, 공유 − 1)
}

func (b balance) overloaded(node string) bool { return b.m[node] > b.ceil }

// seatGroup 은 평가용 그룹: 구성원 노드 id 와 복제 그룹인지.
type seatGroup struct {
	id      uint32
	replica bool
	nodes   []string
}

func (s *Service) seatGroups() []seatGroup {
	var out []seatGroup
	for _, g := range s.sortedGroups() {
		out = append(out, seatGroup{id: g.ID, replica: g.Scheme != SchemeEC, nodes: memberIDs(g)})
	}
	return out
}

// assess 는 groups 배치를 살아 있는 노드 up 위에서 평가한다.
func assess(groups []seatGroup, up []string) balance {
	b := balance{m: map[string]int{}, nodes: len(up)}
	for _, id := range up {
		b.m[id] = 0
	}
	for _, g := range groups {
		for _, n := range g.nodes {
			b.seats++
			if _, ok := b.m[n]; ok {
				b.m[n]++
			}
		}
	}
	if b.nodes == 0 {
		return b
	}
	b.ceil = (b.seats + b.nodes - 1) / b.nodes
	for _, c := range b.m {
		b.max = max(b.max, c)
		if c > b.ceil {
			b.excess += c - b.ceil
		}
	}
	for i, a := range groups {
		if !a.replica {
			continue
		}
		for _, c := range groups[i+1:] {
			if n := shared(a.nodes, c.nodes); c.replica && n >= 2 {
				b.overlaps = append(b.overlaps, [2]uint32{a.id, c.id})
				b.overlap += n - 1
			}
		}
	}
	return b
}

func shared(a, b []string) int {
	n := 0
	for _, x := range a {
		for _, y := range b {
			if x == y {
				n++
			}
		}
	}
	return n
}

func (s *Service) upIDs() []string {
	var out []string
	for _, n := range s.upNodes() {
		out = append(out, n.ID)
	}
	return out
}

// rebalancePaused 는 지금 재균형을 쉬어야 하는 이유다(없으면 "").
func (s *Service) rebalancePaused() string {
	now := s.cfg.Now()
	for _, g := range s.sortedGroups() {
		if g.Move != nil {
			return fmt.Sprintf("그룹 %d 를 옮기는 중", g.ID)
		}
		if len(g.Members) < s.groupSize(g) {
			return fmt.Sprintf("그룹 %d 구성원이 모자람", g.ID)
		}
		for _, m := range g.Members {
			n := s.nodes[m.NodeID]
			if m.State == Syncing {
				return fmt.Sprintf("그룹 %d 고장 대체(재복제) 진행 중", g.ID)
			}
			if !s.isUp(n) {
				return fmt.Sprintf("그룹 %d 구성원 %s 가 내려가 있음", g.ID, m.NodeID)
			}
		}
	}
	for _, n := range s.nodes {
		if !s.isUp(n) && now.Sub(n.LastSeen) <= s.cfg.ReplaceAfter {
			return fmt.Sprintf("노드 %s 가 잠깐 내려가 있음(대체 전)", n.ID)
		}
		if s.isUp(n) && s.suspected(n) {
			return fmt.Sprintf("노드 %s 가 의심받는 중", n.ID)
		}
	}
	return ""
}

// rebalance 는 RebalanceInterval 마다 옮길 자리 하나를 찾아 옮기기 시작한다.
func (s *Service) rebalance() error {
	now := s.cfg.Now()
	if !s.lastRebalance.IsZero() && now.Sub(s.lastRebalance) < s.cfg.RebalanceInterval {
		return nil
	}
	if reason := s.rebalancePaused(); reason != "" {
		return nil // 쉬는 동안은 주기를 세지 않는다 — 풀리면 바로 본다
	}
	s.lastRebalance = now
	plan, ok := s.planMove()
	if !ok {
		return nil
	}
	return s.startMove(plan)
}

// movePlan 은 그룹 group 의 position 자리를 to 로 옮기는 계획과 그 전후 평가다.
type movePlan struct {
	group         *Group
	position      int
	to            *Node
	before, after balance
}

// planMove 는 몰린 그룹을 (과적 노드를 많이 포함한 순, 같으면 오래된 순으로) 보며 쏠림을 실제로 줄이는 옮기기를 찾는다.
func (s *Service) planMove() (movePlan, bool) {
	up := s.upIDs()
	seats := s.seatGroups()
	cur := assess(seats, up)
	if cur.excess == 0 && cur.overlap == 0 {
		return movePlan{}, false
	}
	overlapping := map[uint32][]uint32{} // 그룹 → 겹치는 상대 그룹
	for _, p := range cur.overlaps {
		overlapping[p[0]] = append(overlapping[p[0]], p[1])
		overlapping[p[1]] = append(overlapping[p[1]], p[0])
	}
	type crowded struct {
		g          *Group
		overloaded int
	}
	var list []crowded
	for _, g := range s.sortedGroups() {
		c := crowded{g: g}
		for _, m := range g.Members {
			if cur.overloaded(m.NodeID) {
				c.overloaded++
			}
		}
		if c.overloaded > 0 || len(overlapping[g.ID]) > 0 {
			list = append(list, c)
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].overloaded != list[j].overloaded {
			return list[i].overloaded > list[j].overloaded
		}
		if !list[i].g.CreatedAt.Equal(list[j].g.CreatedAt) {
			return list[i].g.CreatedAt.Before(list[j].g.CreatedAt)
		}
		return list[i].g.ID < list[j].g.ID
	})
	index := map[uint32]int{}
	for i, sg := range seats {
		index[sg.id] = i
	}
	for _, c := range list {
		g := c.g
		gi := index[g.ID]
		var best *movePlan
		for p, m := range g.Members {
			if !s.mayLeave(m.NodeID, cur, overlapping[g.ID]) {
				continue
			}
			for _, t := range s.moveTargets(g, p) {
				trial := append([]seatGroup{}, seats...)
				nodes := memberIDs(g)
				nodes[p] = t.ID
				trial[gi] = seatGroup{id: g.ID, replica: seats[gi].replica, nodes: nodes}
				after := assess(trial, up)
				if !improves(cur, after) || (seats[gi].replica && createsOverlap(trial, gi, seats[gi].nodes)) {
					continue
				}
				plan := movePlan{group: g, position: p, to: t, before: cur, after: after}
				if best == nil || s.betterPlan(plan, *best) {
					best = &plan
				}
			}
		}
		if best != nil {
			return *best, true
		}
	}
	return movePlan{}, false
}

// mayLeave 는 node 가 그룹 g 에서 나갈 후보인지다: 과적 노드이거나, 겹치는 복제 그룹과 공유하는 노드.
func (s *Service) mayLeave(node string, cur balance, partners []uint32) bool {
	if cur.overloaded(node) {
		return true
	}
	for _, other := range partners {
		if o := s.groups[other]; o != nil && s.isMember(o, node) {
			return true
		}
	}
	return false
}

// moveTargets 는 그룹 g 의 position 자리를 받을 수 있는 노드다: 살아 있고 의심받지 않고, 그 그룹의 blob 을 하나도 갖고
// 있지 않으며 옛 구성원 기록도 없고(지워야 할 옛 사본·다른 자리 조각이 섞이지 않게), 그룹의 다른 구성원과 호스트가
// 다르고 받아도 그 DC 가 DC 상한을 넘지 않는다(spec 6.5절). 클러스터 구성으로 상한을 지킬 수 없는 작은 클러스터에서는
// 호스트 분리·상한 대신 "그룹의 가장 붐비는 DC 보다 더 붐비게 하지 않는다"만 지킨다. 받는 노드를 줄이기만 하므로
// improves 의 수렴(흔들림 없음)은 그대로다.
func (s *Service) moveTargets(g *Group, position int) []*Node {
	var others []*Node
	for i, n := range s.memberNodes(g) {
		if i != position {
			others = append(others, n)
		}
	}
	sp := s.spreadOf(g)
	strict := s.topologyAllows(sp)
	worst := 0
	for _, c := range dcCounts(s.memberNodes(g)) {
		worst = max(worst, c)
	}
	inDC := dcCounts(others)
	var out []*Node
	for _, n := range s.upNodes() {
		if s.suspected(n) || s.isMember(g, n.ID) || n.Groups[g.ID] > 0 || s.formerMembers[g.ID][n.ID] {
			continue
		}
		if strict && !sp.fits(n, others) || !strict && inDC[n.DC]+1 > max(sp.cap, worst) {
			continue
		}
		out = append(out, n)
	}
	return out
}

// improves 는 after 가 before 보다 실제로 나은지다: 과적 초과분·겹침 초과분·겹치는 쌍 수·max m(n) 이 하나도 늘지
// 않고, 과적 초과분이나 겹침 초과분 중 하나는 준다. (과적 초과분 + 겹침 초과분) 이 매번 줄어드는 음 아닌 정수라
// 옮기기가 끝없이 이어지지 않는다(흔들림 없음).
func improves(before, after balance) bool {
	if after.excess > before.excess || after.overlap > before.overlap || len(after.overlaps) > len(before.overlaps) ||
		after.max > before.max {
		return false
	}
	return after.excess < before.excess || after.overlap < before.overlap
}

// createsOverlap 은 trial[gi](바뀐 복제 그룹)가 어떤 복제 그룹과 바뀌기 전(old)보다 더 겹치게 되는지다 — 받는 노드는
// 다른 복제 그룹과 새 겹침을 만들지 않아야 한다.
func createsOverlap(trial []seatGroup, gi int, old []string) bool {
	for j, o := range trial {
		if j == gi || !o.replica {
			continue
		}
		if n := shared(trial[gi].nodes, o.nodes); n >= 2 && n > shared(old, o.nodes) {
			return true
		}
	}
	return false
}

// betterPlan 은 같은 그룹 안의 두 계획 중 a 가 나은지다: 남는 초과분·겹침이 적은 것, 나가는 노드가 더 많이 쥔 것,
// 받는 노드가 덜 쥔 것, 여유 공간이 큰 것, id.
func (s *Service) betterPlan(a, b movePlan) bool {
	if a.after.excess != b.after.excess {
		return a.after.excess < b.after.excess
	}
	if a.after.overlap != b.after.overlap {
		return a.after.overlap < b.after.overlap
	}
	if a.after.max != b.after.max {
		return a.after.max < b.after.max
	}
	la, lb := a.before.m[a.group.Members[a.position].NodeID], b.before.m[b.group.Members[b.position].NodeID]
	if la != lb {
		return la > lb
	}
	if ta, tb := a.before.m[a.to.ID], b.before.m[b.to.ID]; ta != tb {
		return ta < tb
	}
	if a.to.FreeBytes != b.to.FreeBytes {
		return a.to.FreeBytes > b.to.FreeBytes
	}
	if a.to.ID != b.to.ID {
		return a.to.ID < b.to.ID
	}
	return a.position < b.position
}

func (s *Service) startMove(p movePlan) error {
	g := p.group
	mv := &Move{Position: p.position, From: g.Members[p.position].NodeID, To: p.to.ID, StartedAt: s.cfg.Now()}
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO moves VALUES (?,?,?,?,?)`, g.ID, mv.Position, mv.From, mv.To,
		mv.StartedAt.UnixMilli()); err != nil {
		return err
	}
	g.Move = mv
	s.cfg.Log.Info("재균형 — 계획된 대체 시작", "group", g.ID, "kind", kindOf(g).String(), "position", mv.Position,
		"from", mv.From, "to", mv.To, "ceil", p.before.ceil,
		"max_before", p.before.max, "max_after", p.after.max,
		"excess_before", p.before.excess, "excess_after", p.after.excess,
		"overlap_before", p.before.overlap, "overlap_after", p.after.overlap)
	return nil
}

func (s *Service) deleteMove(g *Group) error {
	if _, err := s.db.Exec(`DELETE FROM moves WHERE group_id = ?`, g.ID); err != nil {
		return err
	}
	g.Move = nil
	return nil
}

// completeMove 는 옮겨 받은 노드가 다 채웠다고 알렸을 때 자리를 넘긴다. 옛 노드는 옛 구성원이 되어, 그룹이 온전하면
// 다음 하트비트 응답에서 그 그룹을 지우라는 지시를 받는다.
func (s *Service) completeMove(g *Group) error {
	mv := g.Move
	if err := s.recordFormer(g.ID, mv.From); err != nil {
		return err
	}
	if err := s.setMember(g, mv.Position, Member{NodeID: mv.To, State: InSync}); err != nil {
		return err
	}
	if err := s.deleteMove(g); err != nil {
		return err
	}
	after := assess(s.seatGroups(), s.upIDs())
	s.cfg.Log.Info("재균형 — 계획된 대체 완료", "group", g.ID, "position", mv.Position, "from", mv.From, "to", mv.To,
		"took", s.cfg.Now().Sub(mv.StartedAt).Round(time.Millisecond).String(),
		"ceil", after.ceil, "max", after.max, "excess", after.excess, "overlap", after.overlap)
	return nil
}

// promoteMove 는 옮기던 자리의 옛 노드를 잃었을 때(ReplaceAfter 넘게 다운) 옮겨 받던 노드를 고장 대체 구성원(Syncing)으로
// 올린다. 지시가 평소 재복제로 바뀌어도 데이터 노드는 이미 받은 blob 을 건너뛰고 잇는다.
func (s *Service) promoteMove(g *Group) error {
	mv := g.Move
	if err := s.recordFormer(g.ID, mv.From); err != nil {
		return err
	}
	if err := s.setMember(g, mv.Position, Member{NodeID: mv.To, State: Syncing}); err != nil {
		return err
	}
	if err := s.deleteMove(g); err != nil {
		return err
	}
	s.cfg.Log.Warn("옮기던 자리의 옛 구성원을 잃었다 — 옮겨 받던 노드를 대체 구성원으로", "group", g.ID,
		"position", mv.Position, "lost", mv.From, "replacement", mv.To)
	return nil
}

// tendMoves 는 옮겨 받던 노드가 내려가면 옮기기를 그만둔다 — 그룹이 바로 쓰기로 돌아오게. 그 노드가 받아 둔 사본은
// 옛 구성원 기록으로 돌아왔을 때 지우게 한다. 쏠림이 남아 있으면 나중에 다시 옮긴다.
func (s *Service) tendMoves() error {
	for _, g := range s.sortedGroups() {
		mv := g.Move
		if mv == nil || s.isUp(s.nodes[mv.To]) {
			continue
		}
		if err := s.recordFormer(g.ID, mv.To); err != nil {
			return err
		}
		if err := s.deleteMove(g); err != nil {
			return err
		}
		s.cfg.Log.Warn("재균형 — 옮겨 받던 노드가 내려가 옮기기를 그만둔다", "group", g.ID, "position", mv.Position,
			"from", mv.From, "to", mv.To)
	}
	return nil
}

// moveCopying 은 기다림(RebalanceDrain)이 끝나 복사를 지시할 때인지다. 그 전에 배정받은 쓰기가 끝나야
// 새 구성원이 뽑는 목록에 들어간다.
func (s *Service) moveCopying(mv *Move) bool {
	return !s.cfg.Now().Before(mv.StartedAt.Add(s.cfg.RebalanceDrain))
}

// moveInstruction 은 옮겨 받는 노드에게 보낼 복사 지시다. 출처는 옛 노드(그 자리의 데이터를 그대로 가졌다).
// 옛 노드에 닿지 못하면 다른 동기화된 구성원 — 복제는 거기서 복사하고, 소거 코드는 조각을 재구성한다.
func (s *Service) moveInstruction(g *Group) (SyncInstruction, bool) {
	mv := g.Move
	source := ""
	if from := s.nodes[mv.From]; s.isUp(from) && !s.suspected(from) {
		source = from.URL
	} else {
		source = s.syncSource(g)
	}
	if source == "" {
		return SyncInstruction{}, false
	}
	rate := s.cfg.RebalanceRate
	if rate < 0 {
		rate = 0
	}
	in := SyncInstruction{Group: g.ID, Source: source, Move: true, RateBytesPerSec: rate}
	if g.Scheme == SchemeEC {
		in.Scheme, in.Shard = SchemeEC, mv.Position
		in.DataShards, in.ParityShards = g.Code.K, g.Code.M
		for _, m := range g.Members {
			in.Members = append(in.Members, urlOf(s.nodes[m.NodeID])) // 그 자리는 아직 옛 노드다
		}
	}
	return in, true
}

// BalanceView 는 클러스터 맵에 싣는 쏠림 평가다(운영·측정용).
type BalanceView struct {
	Enabled    bool           `json:"enabled"`
	Seats      int            `json:"seats"`  // M
	Nodes      int            `json:"nodes"`  // N(살아 있는 노드)
	Ceil       int            `json:"ceil"`   // ⌈M/N⌉
	Max        int            `json:"max"`    // max m(n)
	Excess     int            `json:"excess"` // Σ max(0, m(n) − ⌈M/N⌉)
	Overloaded []string       `json:"overloaded"`
	Overlaps   [][2]uint32    `json:"overlaps"`   // 노드를 2개 이상 공유하는 복제 그룹 쌍
	Overlap    int            `json:"overlap"`    // 겹침 초과분 Σ max(0, 공유 − 1)
	Membership map[string]int `json:"membership"` // m(n)
	Paused     string         `json:"paused,omitempty"`
}

func (s *Service) balanceView() BalanceView {
	b := assess(s.seatGroups(), s.upIDs())
	v := BalanceView{Enabled: s.cfg.Rebalance, Seats: b.seats, Nodes: b.nodes, Ceil: b.ceil, Max: b.max,
		Excess: b.excess, Overloaded: []string{}, Overlaps: b.overlaps, Overlap: b.overlap, Membership: b.m}
	if v.Overlaps == nil {
		v.Overlaps = [][2]uint32{}
	}
	for id := range b.m {
		if b.overloaded(id) {
			v.Overloaded = append(v.Overloaded, id)
		}
	}
	sort.Strings(v.Overloaded)
	if s.cfg.Rebalance {
		v.Paused = s.rebalancePaused()
	}
	return v
}
