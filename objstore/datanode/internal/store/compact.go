package store

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// BlobMeta 는 목록에 나오는 blob 요약이다. 쓰레기 수집(API 서비스)·복구(다른 데이터 노드)가 쓴다.
type BlobMeta struct {
	ID        BlobID
	CRC32C    uint32
	Shard     *Shard // 소거 코드 조각이면 있다. Size 는 조각 크기다
	Size      int64
	CreatedAt time.Time
}

// List 는 그룹 group 의, 삭제되지 않았고 createdBefore 전에 만들어진 blob 을 id 순으로 after 다음부터
// limit 개 준다. 막 만들어진 blob(메타데이터 커밋 전일 수 있다)을 빼려고 createdBefore 를 받는다.
func (s *Store) List(group uint32, after string, createdBefore time.Time, limit int) ([]BlobMeta, error) {
	rows, err := s.db.Query(`SELECT blob_id, length, crc32c, created_at, `+shardSelect+` FROM blobs
		WHERE group_id = ? AND deleted_at IS NULL AND blob_id > ? AND created_at < ? ORDER BY blob_id LIMIT ?`,
		group, after, createdBefore.UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BlobMeta
	for rows.Next() {
		var id string
		var meta BlobMeta
		var created int64
		var sc shardCols
		if err := rows.Scan(append([]any{&id, &meta.Size, &meta.CRC32C, &created}, sc.dest()...)...); err != nil {
			return nil, err
		}
		meta.Shard = sc.shard()
		if meta.ID, err = ParseBlobID(id); err != nil {
			return nil, err
		}
		meta.CreatedAt = time.UnixMilli(created)
		out = append(out, meta)
	}
	return out, rows.Err()
}

// Stats 는 디스크 사용 현황이다. LiveBytes 는 살아 있는 needle 이 차지하는 크기(패딩 포함)다.
type Stats struct {
	Volumes       int   `json:"volumes"`
	SealedVolumes int   `json:"sealed_volumes"`
	Bytes         int64 `json:"bytes"`
	LiveBytes     int64 `json:"live_bytes"`
	LiveBlobs     int   `json:"live_blobs"`
	DeletedBlobs  int   `json:"deleted_blobs"`
	CorruptBlobs  int   `json:"corrupt_blobs"`
}

func (s *Store) Stats() (Stats, error) {
	var st Stats
	err := s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(sealed), 0), COALESCE(SUM(size), 0) FROM volumes`).
		Scan(&st.Volumes, &st.SealedVolumes, &st.Bytes)
	if err != nil {
		return st, err
	}
	err = s.db.QueryRow(`SELECT
			COALESCE(SUM(CASE WHEN deleted_at IS NULL THEN `+needleSizeSQL+` END), 0),
			COUNT(CASE WHEN deleted_at IS NULL THEN 1 END),
			COUNT(deleted_at),
			COUNT(CASE WHEN deleted_at IS NULL AND corrupt_at IS NOT NULL THEN 1 END)
		FROM blobs`).Scan(&st.LiveBytes, &st.LiveBlobs, &st.DeletedBlobs, &st.CorruptBlobs)
	return st, err
}

// VolumeInfo 는 볼륨 파일 하나다. 하트비트로 배치 서비스의 클러스터 맵(교재 그림 9 의 Partition)에 싣는다.
type VolumeInfo struct {
	ID     uint32 `json:"id"`
	Bytes  int64  `json:"bytes"`  // 매핑에 커밋된 끝(파일 크기)
	Blobs  int    `json:"blobs"`  // 살아 있는 blob 수
	Sealed bool   `json:"sealed"` // 거짓이면 쓰기 볼륨
}

// Volumes 는 볼륨 파일들을 번호 순으로 돌려준다.
func (s *Store) Volumes() ([]VolumeInfo, error) {
	rows, err := s.db.Query(`SELECT v.volume_id, v.size, v.sealed,
			(SELECT COUNT(*) FROM blobs b WHERE b.volume_id = v.volume_id AND b.deleted_at IS NULL)
		FROM volumes v ORDER BY v.volume_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VolumeInfo{}
	for rows.Next() {
		var v VolumeInfo
		var sealed int
		if err := rows.Scan(&v.ID, &v.Bytes, &sealed, &v.Blobs); err != nil {
			return nil, err
		}
		v.Sealed = sealed != 0
		out = append(out, v)
	}
	return out, rows.Err()
}

// GroupCounts 는 그룹별 살아 있는 blob 수다. 하트비트로 배치 서비스에 알린다.
func (s *Store) GroupCounts() (map[uint32]int, error) {
	rows, err := s.db.Query(`SELECT group_id, COUNT(*) FROM blobs WHERE deleted_at IS NULL GROUP BY group_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[uint32]int{}
	for rows.Next() {
		var group uint32
		var n int
		if err := rows.Scan(&group, &n); err != nil {
			return nil, err
		}
		counts[group] = n
	}
	return counts, rows.Err()
}

// CompactReport 는 압축 한 번의 결과다.
type CompactReport struct {
	Volumes        int   `json:"volumes"`
	MovedBlobs     int   `json:"moved_blobs"`
	MovedBytes     int64 `json:"moved_bytes"`
	ReclaimedBytes int64 `json:"reclaimed_bytes"`
}

// compactBatchBytes 만큼 옮길 때마다 fsync·매핑 커밋을 하고 쓰기 잠금을 놓는다 — 압축 중에도 업로드가 오래
// 기다리지 않게 한다.
const compactBatchBytes = 32 << 20

// Compact 는 쓰레기 비율이 minGarbageRatio 이상인 봉인 볼륨을 압축한다(spec/objstore-design.md 5.2절).
// 살아 있는 needle 을 쓰기 볼륨으로 옮기고 매핑만 바꾼 뒤 옛 볼륨을 은퇴시킨다. blob id 는 그대로다.
func (s *Store) Compact(minGarbageRatio float64) (CompactReport, error) {
	s.compactMu.Lock()
	defer s.compactMu.Unlock()

	type candidate struct {
		id         uint32
		size, live int64
	}
	rows, err := s.db.Query(`SELECT v.volume_id, v.size, COALESCE(SUM(` + needleSizeSQL + `), 0)
		FROM volumes v LEFT JOIN blobs b ON b.volume_id = v.volume_id AND b.deleted_at IS NULL
		WHERE v.sealed = 1 GROUP BY v.volume_id ORDER BY v.volume_id`)
	if err != nil {
		return CompactReport{}, err
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.size, &c.live); err != nil {
			rows.Close()
			return CompactReport{}, err
		}
		if c.size == 0 || 1-float64(c.live)/float64(c.size) >= minGarbageRatio {
			candidates = append(candidates, c)
		}
	}
	rows.Close()

	var rep CompactReport
	for _, c := range candidates {
		moved, movedBytes, err := s.compactVolume(c.id)
		if err != nil {
			return rep, fmt.Errorf("볼륨 %d 압축: %w", c.id, err)
		}
		rep.Volumes++
		rep.MovedBlobs += moved
		rep.MovedBytes += movedBytes
		rep.ReclaimedBytes += c.size - movedBytes
	}
	return rep, nil
}

type liveNeedle struct {
	id          string
	format      int
	offset, len int64
}

func (s *Store) compactVolume(volume uint32) (int, int64, error) {
	rows, err := s.db.Query(`SELECT blob_id, format, offset, length FROM blobs
		WHERE volume_id = ? AND deleted_at IS NULL ORDER BY offset`, volume)
	if err != nil {
		return 0, 0, err
	}
	var live []liveNeedle
	for rows.Next() {
		var n liveNeedle
		if err := rows.Scan(&n.id, &n.format, &n.offset, &n.len); err != nil {
			rows.Close()
			return 0, 0, err
		}
		live = append(live, n)
	}
	rows.Close()

	src, err := os.Open(volumePath(s.dir, volume))
	if err != nil {
		return 0, 0, err
	}
	defer src.Close()

	var movedBytes int64
	for start := 0; start < len(live); {
		end, bytes, err := s.moveBatch(src, live, start)
		if err != nil {
			return 0, 0, err
		}
		movedBytes += bytes
		start = end
	}

	// 남은 행은 삭제 표시된 blob 뿐이다. 행을 지운 뒤 파일을 은퇴시킨다 — 그 사이에 죽으면 기동 시 고아 파일로 지워진다.
	s.dbw.Lock()
	defer s.dbw.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, err
	}
	_, err1 := tx.Exec(`DELETE FROM blobs WHERE volume_id = ?`, volume)
	_, err2 := tx.Exec(`DELETE FROM volumes WHERE volume_id = ?`, volume)
	if err := errors.Join(err1, err2); err != nil {
		tx.Rollback()
		return 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return len(live), movedBytes, s.handles.retire(volume)
}

// moveBatch 는 live[start:] 에서 compactBatchBytes 정도를 쓰기 볼륨 하나에 옮기고 매핑을 커밋한다. 볼륨은 업로드와
// 같은 규칙(acquireVolume)으로 고른다 — 압축이 한 볼륨을 잡고 있어도 업로드는 다른 쓰기 볼륨에 쓴다.
// 그 볼륨이 차면 거기까지 커밋하고 끝낸다(다음 호출이 다른 볼륨에 이어 쓴다). 옮긴 끝 위치를 돌려준다.
func (s *Store) moveBatch(src *os.File, live []liveNeedle, start int) (int, int64, error) {
	v, err := s.acquireVolume(needleSize(live[start].format, live[start].len))
	if err != nil {
		return 0, 0, err
	}
	committed := v.size
	defer func() { s.releaseVolume(v, committed) }()
	type move struct {
		id     string
		offset int64
	}
	var moves []move
	var bytes int64
	end := start
	writeAt := v.size
	for end < len(live) && bytes < compactBatchBytes {
		n := needleSize(live[end].format, live[end].len) // 형식은 그대로 옮긴다(needle 을 통째로 복사)
		if writeAt > v.size && writeAt+n > s.opts.VolumeMax {
			break // 이 볼륨은 찼다. 여기까지 커밋한다.
		}
		if _, err := io.Copy(io.NewOffsetWriter(v.f, writeAt), io.NewSectionReader(src, live[end].offset, n)); err != nil {
			v.f.Truncate(v.size)
			return 0, 0, err
		}
		moves = append(moves, move{id: live[end].id, offset: writeAt})
		writeAt += n
		bytes += n
		end++
	}
	if err := v.f.Sync(); err != nil {
		v.f.Truncate(v.size)
		return 0, 0, err
	}
	err = func() error {
		s.dbw.Lock()
		defer s.dbw.Unlock()
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		for _, m := range moves {
			if _, err := tx.Exec(`UPDATE blobs SET volume_id = ?, offset = ? WHERE blob_id = ?`, v.id, m.offset, m.id); err != nil {
				tx.Rollback()
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE volumes SET size = ? WHERE volume_id = ?`, writeAt, v.id); err != nil {
			tx.Rollback()
			return err
		}
		return tx.Commit()
	}()
	if err != nil {
		v.f.Truncate(v.size)
		return 0, 0, err
	}
	committed = writeAt
	return end, bytes, nil
}
