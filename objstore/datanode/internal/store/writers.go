package store

import (
	"database/sql"
	"errors"
	"fmt"
	"math/bits"
	"os"
	"sort"
	"sync"
)

// 쓰기 볼륨 N개(spec/objstore-design.md 3.2절).
//
// 교재 「여러 작은 객체를 큰 파일 하나에」는 읽기·쓰기 파일이 하나면 쓰기가 직렬이 되어 코어가 많을수록 막힌다고 하고
// "코어마다 전용 읽기·쓰기 파일"을 답으로 든다. 우리는 코어 수가 아니라 그 로그만큼(기본: 코어 2개까지는 코어 수, 그 위는 ⌈log2 GOMAXPROCS⌉) 쓰기
// 볼륨을 열어 둔다 — 디스크 하나에 fsync 를 동시에 너무 많이 걸어도 빨라지지 않고, 열린 볼륨마다 끝이 덜 찬 채로
// 남기 때문이다.
//
// 쓰기 하나는 볼륨 하나를 "잡고"(busy) 이어 붙이기 + fsync 를 한 뒤 매핑을 커밋하고 놓는다. 볼륨마다 잡는 쓰기는
// 하나뿐이므로 볼륨의 f·size 는 잡은 쓰기만 바꾼다. 매핑 커밋은 SQLite 가 단일 작성자라 dbw 로 직렬이다.

// ErrClosed 는 닫힌 저장 엔진에 쓰려 할 때다.
var ErrClosed = errors.New("저장 엔진이 닫혔다")

// writeVolume 은 열려 있는(봉인 안 된) 쓰기 볼륨이다. 필드는 pool.mu 아래에서 바꾼다. busy 인 동안에는 잡은
// 쓰기가 f 에 쓰고 size 를 읽는다(size 를 바꾸는 것은 놓을 때 pool.mu 아래에서다).
type writeVolume struct {
	id   uint32
	f    *os.File
	size int64
	busy bool
	// sealWanted 는 지금 쓰는 쓰기가 놓으면 바로 봉인하라는 표시다. 표시된 볼륨은 새 쓰기에 주지 않는다.
	sealWanted bool
}

type writePool struct {
	mu     sync.Mutex
	cond   *sync.Cond
	vols   []*writeVolume
	nextID uint32 // 새 볼륨 번호. 단조 증가 — 압축으로 지운 번호를 다시 쓰지 않는다(읽는 중인 옛 파일과 겹치지 않게)
	closed bool
	// queue 는 기다리는 쓰기(온 순서)다. 쉬는 볼륨은 그것이 들어가는 가장 앞의 기다리는 쓰기가 가져간다 — 깨우기는
	// Broadcast 라 순서가 없고 새로 온 쓰기가 끼어들 수 있어, 그대로 두면 동시 쓰기 16 에서 p99 가 p50 의 200배였다(3-5 측정).
	queue []*waiter
}

type waiter struct{ n int64 }

// defaultWriteVolumes 는 코어 2개까지는 코어 수, 그 위로는 코어 수의 로그다(사용자 규칙):
// 1 → 1, 2 → 2, 4 → 2, 8 → 3, 16 → 4, 28 → 5. 즉 procs ≤ 2 면 max(1, procs), 아니면 ⌈log2 procs⌉.
func defaultWriteVolumes(procs int) int {
	if procs <= 2 {
		return max(1, procs)
	}
	return bits.Len(uint(procs - 1)) // ⌈log2 procs⌉
}

// minNeedle 은 가장 작은 needle(빈 blob)의 크기다. 남은 공간이 이보다 작으면 아무것도 들어가지 않는다.
var minNeedle = needleSize(formatCurrent, 0)

func (s *Store) remaining(v *writeVolume) int64 { return s.opts.VolumeMax - v.size }

// fits: 볼륨이 비어 있으면 한도보다 큰 needle 도 받는다(혼자 한 볼륨을 차지한다).
func (s *Store) fits(v *writeVolume, n int64) bool {
	return v.size == 0 || v.size+n <= s.opts.VolumeMax
}

// acquireVolume 은 needle 크기 n 을 받을 쓰기 볼륨을 골라 잡는다. 다 쓰면 releaseVolume 으로 놓는다.
//
// 고르는 순서(3-5절의 결정 표):
//  1. 비어 있고(아무도 안 쓰는) n 이 들어가는 볼륨 중 남은 공간이 가장 적은 것(best fit — 볼륨을 끝까지 채운다).
//  2. 볼륨이 N개보다 적으면 새 볼륨을 연다.
//  3. 볼륨이 N개다. 남은 공간이 봉인 여유(SealSlack)보다 작은 쉬는 볼륨이 있으면 봉인하고 그 자리에 새 볼륨을 연다
//     (거의 찬 볼륨이 자리를 막아 쓰기가 한 볼륨에 몰리지 않게).
//  4. n 이 들어가는 볼륨이 쓰는 중이면 그것을 기다린다(처리량 우선 — 볼륨을 더 늘리지 않는다).
//  5. 어디에도 안 들어간다(큰 needle): 거의 찬 볼륨이 쓰는 중이면 놓을 때 봉인하라고 표시하고 기다린다.
//     거의 찬 볼륨이 없으면 쉬는 볼륨 중 가장 찬 것을 봉인한다. 모두 쓰는 중이면 기다린다.
//
// 기다림은 온 순서다: 쉬는 볼륨이라도 먼저 기다리던 쓰기의 needle 이 들어가면 그 쓰기에 양보한다(1 에서 빼고 4 로).
// 먼저 온 쓰기에 안 들어가는 볼륨(작은 needle 만 들어가는 거의 찬 볼륨)은 뒤의 쓰기가 가져가도 된다.
func (s *Store) acquireVolume(n int64) (*writeVolume, error) {
	p := &s.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	me := &waiter{n: n}
	queued := false
	defer func() {
		if queued {
			p.leaveQueue(me)
		}
	}()
	for {
		if p.closed {
			return nil, ErrClosed
		}
		earlier := p.queue
		if queued {
			earlier = p.queue[:p.position(me)]
		}
		var best, nearFullIdle, fullestIdle, nearFullBusy *writeVolume
		fitsBusy, sealPending := false, false
		for _, v := range p.vols {
			if v.sealWanted {
				sealPending = true
				continue
			}
			nearFull := s.remaining(v) < s.opts.SealSlack
			switch {
			case v.busy:
				if s.fits(v, n) {
					fitsBusy = true
				}
				if nearFull && (nearFullBusy == nil || v.size > nearFullBusy.size) {
					nearFullBusy = v
				}
			case s.fits(v, n) && !s.wantedBy(v, earlier):
				if best == nil || v.size > best.size {
					best = v
				}
			case s.fits(v, n):
				fitsBusy = true // 먼저 기다리던 쓰기의 몫이다
			default:
				if fullestIdle == nil || v.size > fullestIdle.size {
					fullestIdle = v
				}
				if nearFull && (nearFullIdle == nil || v.size > nearFullIdle.size) {
					nearFullIdle = v
				}
			}
		}
		switch {
		case best != nil: // 1
			best.busy = true
			return best, nil
		case len(p.vols) < s.opts.WriteVolumes: // 2
			v, err := s.openVolumeLocked()
			if err != nil {
				return nil, err
			}
			v.busy = true
			return v, nil
		case nearFullIdle != nil: // 3
			if err := s.sealLocked(nearFullIdle); err != nil {
				return nil, err
			}
			continue
		case fitsBusy || sealPending: // 4 (봉인 표시된 볼륨이 놓이면 자리가 난다)
		case nearFullBusy != nil: // 5
			nearFullBusy.sealWanted = true
		case fullestIdle != nil: // 5
			if err := s.sealLocked(fullestIdle); err != nil {
				return nil, err
			}
			continue
		}
		if !queued {
			p.queue = append(p.queue, me)
			queued = true
		}
		p.cond.Wait()
	}
}

// wantedBy 는 waiters 중 v 에 들어가는 쓰기가 있는지 본다.
func (s *Store) wantedBy(v *writeVolume, waiters []*waiter) bool {
	for _, w := range waiters {
		if s.fits(v, w.n) {
			return true
		}
	}
	return false
}

func (p *writePool) position(w *waiter) int {
	for i, q := range p.queue {
		if q == w {
			return i
		}
	}
	return len(p.queue)
}

// leaveQueue 는 기다림을 끝낸 쓰기를 줄에서 뺀다. 뒤의 쓰기가 이 쓰기에 양보하던 볼륨을 이제 가져갈 수 있으니 깨운다.
func (p *writePool) leaveQueue(w *waiter) {
	i := p.position(w)
	p.queue = append(p.queue[:i], p.queue[i+1:]...)
	if len(p.queue) > 0 {
		p.cond.Broadcast()
	}
}

// releaseVolume 은 잡은 볼륨을 놓는다. size 는 커밋된 끝이다(실패했으면 잡을 때의 size 그대로).
// 아무 needle 도 들어갈 수 없게 찼거나 봉인 표시가 있으면 바로 봉인한다. 봉인에 실패하면 볼륨은 그대로 남고
// 다음에 고를 때 다시 봉인을 시도한다.
func (s *Store) releaseVolume(v *writeVolume, size int64) {
	p := &s.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	v.size = size
	v.busy = false
	if v.sealWanted || s.remaining(v) < minNeedle {
		if err := s.sealLocked(v); err != nil {
			v.sealWanted = false // 다음 고르기가 다시 판단한다
		}
	}
	p.cond.Broadcast()
}

// openVolumeLocked 는 새 쓰기 볼륨을 연다. 행을 먼저 커밋하고 파일을 만든다 — 그 사이에 죽어도 Open 이 크기 0 의
// 파일을 만든다(행 없는 볼륨 파일은 압축이 남긴 고아뿐이라는 규칙을 지킨다). pool.mu 를 쥔 채로 부른다.
func (s *Store) openVolumeLocked() (*writeVolume, error) {
	p := &s.pool
	id := p.nextID
	s.dbw.Lock()
	_, err := s.db.Exec(`INSERT INTO volumes(volume_id, size) VALUES (?, 0)`, id)
	s.dbw.Unlock()
	if err != nil {
		return nil, err
	}
	p.nextID++
	f, err := os.OpenFile(volumePath(s.dir, id), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	v := &writeVolume{id: id, f: f}
	p.vols = append(p.vols, v)
	return v, nil
}

// sealLocked 는 쉬는 쓰기 볼륨을 봉인(읽기 전용)하고 쓰기 볼륨 목록에서 뺀다. pool.mu 를 쥔 채로 부른다.
// 압축이 살아 있는 needle 을 옮겨 담은 쓰기 볼륨도 여기서 봉인되므로 새 볼륨의 파일 체크섬도 같은 길로 생긴다.
func (s *Store) sealLocked(v *writeVolume) error {
	if v.busy {
		return fmt.Errorf("볼륨 %d 은 쓰는 중이라 봉인할 수 없다", v.id)
	}
	s.dbw.Lock()
	_, err := s.db.Exec(`UPDATE volumes SET sealed = 1 WHERE volume_id = ?`, v.id)
	s.dbw.Unlock()
	if err != nil {
		return err
	}
	v.f.Close()
	// 읽기 전용이 된 파일의 전체 체크섬을 뒤에서 계산해 적는다(교재 그림 20). 1 GiB 를 읽으므로 잠금 안에서 하지 않는다
	s.background(func() { s.baselineVolume(v.id) })
	p := &s.pool
	for i, w := range p.vols {
		if w == v {
			p.vols = append(p.vols[:i], p.vols[i+1:]...)
			break
		}
	}
	return nil
}

// sealVolumes 는 ids 중 쓰기 볼륨인 것을 봉인한다. 쓰는 중이면 놓을 때 봉인되게 표시한다.
func (s *Store) sealVolumes(ids []uint32) error {
	p := &s.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	var errs []error
	for _, id := range ids {
		for _, v := range p.vols {
			if v.id != id || v.size == 0 {
				continue
			}
			if v.busy {
				v.sealWanted = true
			} else {
				errs = append(errs, s.sealLocked(v))
			}
			break
		}
	}
	return errors.Join(errs...)
}

// writeVolumeIDs 는 지금 열린 쓰기 볼륨 번호다(테스트·통계용).
func (s *Store) writeVolumeIDs() []uint32 {
	p := &s.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	ids := make([]uint32, 0, len(p.vols))
	for _, v := range p.vols {
		ids = append(ids, v.id)
	}
	return ids
}

// closePool 은 진행 중인 쓰기가 모두 끝나길 기다린 뒤 쓰기 볼륨 파일을 닫는다. 기다리던 쓰기는 ErrClosed 를 받는다.
func (s *Store) closePool() error {
	p := &s.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.cond.Broadcast()
	for {
		busy := false
		for _, v := range p.vols {
			busy = busy || v.busy
		}
		if !busy {
			break
		}
		p.cond.Wait()
	}
	var errs []error
	for _, v := range p.vols {
		errs = append(errs, v.f.Close())
	}
	p.vols = nil
	return errors.Join(errs...)
}

// openWriteVolumes 는 기동 시 봉인 안 된 볼륨을 모두 쓰기 볼륨으로 연다. 볼륨마다 매핑에 커밋된 끝보다 긴
// 꼬리(이어 붙이고 커밋 전에 죽은 흔적)를 잘라 낸다. N개보다 많으면(설정을 줄였을 때) 덜 찬 것부터 봉인한다.
func (s *Store) openWriteVolumes(rep *OpenReport) error {
	p := &s.pool
	p.cond = sync.NewCond(&p.mu)

	var maxID sql.NullInt64
	if err := s.db.QueryRow(`SELECT MAX(volume_id) FROM volumes`).Scan(&maxID); err != nil {
		return err
	}
	onDisk, err := listVolumes(s.dir)
	if err != nil {
		return err
	}
	p.nextID = uint32(maxID.Int64) + 1
	if len(onDisk) > 0 && onDisk[len(onDisk)-1] >= p.nextID {
		p.nextID = onDisk[len(onDisk)-1] + 1
	}

	rows, err := s.db.Query(`SELECT volume_id, size FROM volumes WHERE sealed = 0 ORDER BY volume_id`)
	if err != nil {
		return err
	}
	type unsealed struct {
		id   uint32
		size int64
	}
	var open []unsealed
	for rows.Next() {
		var u unsealed
		if err := rows.Scan(&u.id, &u.size); err != nil {
			rows.Close()
			return err
		}
		open = append(open, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for _, u := range open {
		f, err := os.OpenFile(volumePath(s.dir, u.id), os.O_RDWR|os.O_CREATE, 0o644)
		if err != nil {
			return err
		}
		st, err := f.Stat()
		if err != nil {
			f.Close()
			return err
		}
		switch {
		case st.Size() > u.size:
			if err := f.Truncate(u.size); err != nil {
				f.Close()
				return err
			}
			if rep.Truncated == nil {
				rep.Truncated = map[uint32]int64{}
			}
			rep.Truncated[u.id] = st.Size() - u.size
			rep.TruncatedBytes += st.Size() - u.size
		case st.Size() < u.size:
			f.Close()
			return fmt.Errorf("%w: 볼륨 %d 파일 %d < 매핑 %d", ErrCorrupt, u.id, st.Size(), u.size)
		}
		p.vols = append(p.vols, &writeVolume{id: u.id, f: f, size: u.size})
	}
	if extra := len(p.vols) - s.opts.WriteVolumes; extra > 0 {
		// 많이 찬 것을 남겨 끝까지 채운다. 덜 찬 것은 봉인한다(압축이 필요하면 옮긴다).
		sorted := append([]*writeVolume(nil), p.vols...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i].size < sorted[j].size })
		for _, v := range sorted[:extra] {
			if err := s.sealLocked(v); err != nil {
				return err
			}
		}
	}
	return nil
}

// WriteVolumeLimit 은 동시에 열어 두는 쓰기 볼륨 수(N)다.
func (s *Store) WriteVolumeLimit() int { return s.opts.WriteVolumes }
