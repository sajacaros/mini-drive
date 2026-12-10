package placement

import (
	"time"
)

// 장애 복구(spec/objstore-design.md 10.4절, 교재 9장 "장애 처리").
//
//  1. 대체: ReplaceAfter 넘게 다운인 구성원을 그룹에 없는 건강한 노드로 바꾼다. 새 구성원은 Syncing 이다.
//  2. 재복제: Syncing 구성원에게 하트비트 응답으로 "이 그룹을 이 출처에서 채워라"를 보낸다. 다 채웠다고 알리면 InSync.
//  3. 정리: 대체된 뒤 돌아온 노드에게 그 그룹을 지우라고 알린다. 단, 그룹이 다시 온전해진(전원 InSync) 뒤에만 —
//     그 전에는 돌아온 노드의 사본도 마지막 보루일 수 있다.

// SyncInstruction 은 Syncing 구성원이 할 일이다: group 의 blob 을 source(동기화된 구성원)에서 끌어와 채운다.
// 소거 코드 그룹이면 복사가 아니라 재구성이다 — 그룹의 부호(DataShards+ParityShards)로, Members(조각 순서) 의
// 다른 조각 k 개를 읽어 자기 조각(Shard)을 계산한다.
type SyncInstruction struct {
	Group        uint32   `json:"group"`
	Source       string   `json:"source"`
	Scheme       string   `json:"scheme,omitempty"`
	DataShards   int      `json:"data_shards,omitempty"`
	ParityShards int      `json:"parity_shards,omitempty"`
	Shard        int      `json:"shard,omitempty"`
	Members      []string `json:"members,omitempty"`
	// Move 면 계획된 대체(재균형, spec 12절)다: 그 자리의 옛 구성원(Members[Shard], 복제면 Source)이 살아 있으므로
	// 소거 코드도 재구성하지 않고 옛 구성원의 조각을 그대로 복사한다. 옛 구성원에 닿지 못하면 재구성으로 넘어간다.
	Move bool `json:"move,omitempty"`
	// RateBytesPerSec 는 옮기는 복사의 초당 바이트 상한이다(0 이면 무제한). Move 일 때만
	RateBytesPerSec int64 `json:"rate_bytes_per_sec,omitempty"`
}

// HeartbeatReply 는 하트비트에 대한 지시다.
type HeartbeatReply struct {
	DropGroups []uint32          `json:"drop_groups"`
	Sync       []SyncInstruction `json:"sync"`
}

// markSynced 는 노드가 다 채웠다고 알린 그룹에서 그 노드를 InSync 로 올린다.
func (s *Service) markSynced(n *Node, synced []uint32) error {
	for _, id := range synced {
		g := s.groups[id]
		if g == nil {
			continue
		}
		if g.Move != nil && g.Move.To == n.ID {
			if err := s.completeMove(g); err != nil {
				return err
			}
			continue
		}
		for i, m := range g.Members {
			if m.NodeID == n.ID && m.State == Syncing {
				if err := s.setMember(g, i, Member{NodeID: n.ID, State: InSync}); err != nil {
					return err
				}
				s.cfg.Log.Info("재복제 완료 — 구성원 동기화됨", "group", id, "node", n.ID)
			}
		}
	}
	return nil
}

// replaceLostMembers 는 ReplaceAfter 넘게 다운인 구성원을 대체한다.
func (s *Service) replaceLostMembers() error {
	now := s.cfg.Now()
	for _, g := range s.sortedGroups() {
		for i, m := range g.Members {
			n := s.nodes[m.NodeID]
			if n != nil && now.Sub(n.LastSeen) <= s.cfg.ReplaceAfter {
				continue
			}
			if g.Move != nil && g.Move.Position == i {
				// 옮기던 자리의 옛 구성원을 잃었다 — 옮겨 받던 노드를 그대로 대체 구성원으로 올린다(이미 채우던 것을 잇는다)
				if err := s.promoteMove(g); err != nil {
					return err
				}
				continue
			}
			replacement := s.pickNodes(s.otherMembers(g, i), 1)
			if len(replacement) == 0 {
				continue // 대신할 노드가 없다. 노드가 붙으면 다시 시도한다
			}
			if err := s.recordFormer(g.ID, m.NodeID); err != nil {
				return err
			}
			if err := s.setMember(g, i, Member{NodeID: replacement[0].ID, State: Syncing}); err != nil {
				return err
			}
			s.cfg.Log.Warn("다운 구성원 대체 — 재복제 시작", "group", g.ID, "lost", m.NodeID,
				"replacement", replacement[0].ID, "down_for", now.Sub(lastSeen(n)).Round(time.Second).String())
		}
	}
	return nil
}

// fillUnderReplicated 는 구성원이 모자란 그룹(노드가 적을 때 받아들인 그룹)에 Syncing 구성원을 더한다.
func (s *Service) fillUnderReplicated() error {
	for _, g := range s.sortedGroups() {
		for len(g.Members) < s.groupSize(g) {
			extra := s.pickNodes(s.otherMembers(g, -1), 1)
			if len(extra) == 0 {
				break
			}
			if err := s.setMember(g, len(g.Members), Member{NodeID: extra[0].ID, State: Syncing}); err != nil {
				return err
			}
			s.cfg.Log.Info("모자란 구성원 추가 — 재복제 시작", "group", g.ID, "node", extra[0].ID)
		}
	}
	return nil
}

// instructionsFor 는 노드 n 에게 보낼 지시를 만든다.
func (s *Service) instructionsFor(n *Node) HeartbeatReply {
	reply := HeartbeatReply{DropGroups: []uint32{}, Sync: []SyncInstruction{}}
	for _, g := range s.sortedGroups() {
		for position, m := range g.Members {
			if m.NodeID != n.ID || m.State != Syncing {
				continue
			}
			source := s.syncSource(g)
			if source == "" {
				continue
			}
			in := SyncInstruction{Group: g.ID, Source: source}
			if g.Scheme == SchemeEC {
				in.Scheme, in.Shard = SchemeEC, position
				in.DataShards, in.ParityShards = g.Code.K, g.Code.M
				for _, member := range g.Members {
					in.Members = append(in.Members, urlOf(s.nodes[member.NodeID]))
				}
			}
			reply.Sync = append(reply.Sync, in)
		}
		if mv := g.Move; mv != nil && mv.To == n.ID && s.moveCopying(mv) {
			if in, ok := s.moveInstruction(g); ok {
				reply.Sync = append(reply.Sync, in)
			}
		}
	}
	for id, count := range n.Groups {
		g := s.groups[id]
		if count == 0 || g == nil || s.isMember(g, n.ID) || !s.formerMembers[id][n.ID] {
			continue
		}
		if g.Move != nil && g.Move.To == n.ID {
			continue // 옮겨 받는 중인 노드다(옛 구성원 기록이 남았더라도 지우게 하지 않는다)
		}
		if s.fullyInSync(g) {
			reply.DropGroups = append(reply.DropGroups, id)
		}
	}
	return reply
}

// forgetDropped 는 돌아온 노드가 그룹을 다 지웠으면(보고 blob 수 0) 옛 구성원 기록을 지운다.
func (s *Service) forgetDropped(n *Node) error {
	for id, members := range s.formerMembers {
		if members[n.ID] && n.Groups[id] == 0 {
			if _, err := s.db.Exec(`DELETE FROM former_members WHERE group_id = ? AND node_id = ?`, id, n.ID); err != nil {
				return err
			}
			delete(members, n.ID)
		}
	}
	return nil
}

// syncSource 는 재복제 출처: 살아 있고 의심받지 않는 동기화된 구성원.
func (s *Service) syncSource(g *Group) string {
	for _, m := range g.Members {
		n := s.nodes[m.NodeID]
		if m.State == InSync && s.isUp(n) && !s.suspected(n) {
			return n.URL
		}
	}
	return ""
}

func (s *Service) fullyInSync(g *Group) bool {
	if len(g.Members) < s.groupSize(g) {
		return false
	}
	for _, m := range g.Members {
		if m.State != InSync || !s.isUp(s.nodes[m.NodeID]) {
			return false
		}
	}
	return true
}

func (s *Service) isMember(g *Group, nodeID string) bool {
	for _, m := range g.Members {
		if m.NodeID == nodeID {
			return true
		}
	}
	return false
}

// otherMembers 는 skip 번째를 뺀 구성원 노드들이다(대체 후보가 그들과 zone 이 겹치지 않게).
// 옮기는 중이면 옮겨 받는 노드도 넣는다 — 그 노드가 같은 그룹의 다른 자리 대체로 뽑히지 않게.
func (s *Service) otherMembers(g *Group, skip int) []*Node {
	var out []*Node
	ids := memberIDs(g)
	if g.Move != nil && g.Move.Position != skip {
		ids = append(ids, g.Move.To)
	}
	for i, id := range ids {
		if i == skip {
			continue
		}
		if n := s.nodes[id]; n != nil {
			out = append(out, n)
		} else {
			out = append(out, &Node{ID: id})
		}
	}
	return out
}

// setMember 는 position 의 구성원을 바꾸거나(같은 위치) 끝에 더한다.
func (s *Service) setMember(g *Group, position int, m Member) error {
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO members VALUES (?,?,?,?)`, g.ID, position, m.NodeID, m.State); err != nil {
		return err
	}
	if position < len(g.Members) {
		g.Members[position] = m
	} else {
		g.Members = append(g.Members, m)
	}
	return nil
}

func (s *Service) recordFormer(group uint32, nodeID string) error {
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO former_members VALUES (?, ?)`, group, nodeID); err != nil {
		return err
	}
	if s.formerMembers[group] == nil {
		s.formerMembers[group] = map[string]bool{}
	}
	s.formerMembers[group][nodeID] = true
	return nil
}

func lastSeen(n *Node) time.Time {
	if n == nil {
		return time.Time{}
	}
	return n.LastSeen
}
