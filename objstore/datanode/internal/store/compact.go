package store

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// BlobMeta 는 목록에 나오는 blob 요약이다. 쓰레기 수집(API 서비스)이 이 목록을 메타데이터와 대조한다.
type BlobMeta struct {
	ID        BlobID
	Size      int64
	CreatedAt time.Time
}

// List 는 삭제되지 않았고 createdBefore 전에 만들어진 blob 을 id 순으로 after 다음부터 limit 개 준다.
// 막 만들어진 blob(메타데이터 커밋 전일 수 있다)을 빼려고 createdBefore 를 받는다.
func (s *Store) List(after string, createdBefore time.Time, limit int) ([]BlobMeta, error) {
	rows, err := s.db.Query(`SELECT blob_id, length, created_at FROM blobs
		WHERE deleted_at IS NULL AND blob_id > ? AND created_at < ? ORDER BY blob_id LIMIT ?`,
		after, createdBefore.UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BlobMeta
	for rows.Next() {
		var id string
		var meta BlobMeta
		var created int64
		if err := rows.Scan(&id, &meta.Size, &created); err != nil {
			return nil, err
		}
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

// needleSizeSQL 은 needleSize 와 같은 계산을 SQL 로 한 것이다(헤더 28 + 데이터 + CRC 4 를 8 바이트로 올림).
const needleSizeSQL = `((28 + length + 4 + 7) / 8) * 8`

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

// Compact 는 쓰레기 비율이 minGarbageRatio 이상인 봉인 볼륨을 압축한다(spec/objstore-design.md 9.2절).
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
	offset, len int64
}

func (s *Store) compactVolume(volume uint32) (int, int64, error) {
	rows, err := s.db.Query(`SELECT blob_id, offset, length FROM blobs
		WHERE volume_id = ? AND deleted_at IS NULL ORDER BY offset`, volume)
	if err != nil {
		return 0, 0, err
	}
	var live []liveNeedle
	for rows.Next() {
		var n liveNeedle
		if err := rows.Scan(&n.id, &n.offset, &n.len); err != nil {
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

// moveBatch 는 live[start:] 에서 compactBatchBytes 정도를 쓰기 볼륨으로 옮기고 매핑을 커밋한다.
// 쓰기 볼륨이 차면 거기까지 커밋하고 끝낸다(다음 호출이 새 볼륨에 이어 쓴다). 옮긴 끝 위치를 돌려준다.
func (s *Store) moveBatch(src *os.File, live []liveNeedle, start int) (int, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil {
		return 0, 0, errors.New("저장 엔진이 닫혔다")
	}
	if s.active.size > 0 && s.active.size+needleSize(live[start].len) > s.opts.VolumeMax {
		if err := s.rollover(); err != nil {
			return 0, 0, err
		}
	}
	v := s.active
	type move struct {
		id     string
		offset int64
	}
	var moves []move
	var bytes int64
	end := start
	writeAt := v.size
	for end < len(live) && bytes < compactBatchBytes {
		n := needleSize(live[end].len)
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
	tx, err := s.db.Begin()
	if err != nil {
		v.f.Truncate(v.size)
		return 0, 0, err
	}
	for _, m := range moves {
		if _, err := tx.Exec(`UPDATE blobs SET volume_id = ?, offset = ? WHERE blob_id = ?`, v.id, m.offset, m.id); err != nil {
			tx.Rollback()
			v.f.Truncate(v.size)
			return 0, 0, err
		}
	}
	if _, err := tx.Exec(`UPDATE volumes SET size = ? WHERE volume_id = ?`, writeAt, v.id); err != nil {
		tx.Rollback()
		v.f.Truncate(v.size)
		return 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		v.f.Truncate(v.size)
		return 0, 0, err
	}
	v.size = writeAt
	if v.size >= s.opts.VolumeMax {
		_ = s.rollover()
	}
	return end, bytes, nil
}
