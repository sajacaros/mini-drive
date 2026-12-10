package store

import (
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"time"
)

// 읽기 검증(spec/objstore-design.md 3.5절, 교재 그림 19 "체크섬 비교 — 다르면 다른 장애 도메인에서 다시 읽는다").
//
// VerifyMax 이하의 blob 은 통째로 메모리에 읽어 CRC 를 맞춰 본 **뒤에** 한 바이트라도 내준다 — Range 요청이어도 전체를
// 검증하고 잘라 준다. 그래서 손상된 사본은 응답 헤더 전에 "손상"으로 답할 수 있고, 읽는 쪽(API·코디네이터)은 그 사본을
// 버리고 다른 구성원·다른 조각으로 넘어간다. 그보다 큰 blob 은 메모리에 담지 않고 흘려보내며, 처음부터 끝까지 읽을 때만
// 끝에서 CRC 를 보고 맞지 않으면 응답을 끊는다(헤더가 이미 나갔으므로).
//
// 손상을 확인하면 그 needle 에 corrupt_at 을 적는다(스크러버와 같은 표시). 이후 그 blob 은 내주지 않고, 표시 훅
// (SetCorruptHook)이 성한 사본으로 고치는 일을 깨운다.

// ErrUnverifiable 은 VerifyMax 보다 커서 내주기 전 검증을 할 수 없는 blob 이다.
var ErrUnverifiable = errors.New("blob 이 검증 상한보다 커서 통째로 검증하지 않는다")

// SetCorruptHook 은 needle 에 손상 표시를 새로 적을 때마다 부를 함수를 정한다(읽기 검증·스크러버 모두).
// 훅은 표시를 적은 고루틴에서 불리므로 오래 걸리면 안 된다(신호만 보내고 돌아갈 것).
func (s *Store) SetCorruptHook(fn func(id BlobID, group uint32)) {
	s.hookMu.Lock()
	s.onCorrupt = fn
	s.hookMu.Unlock()
}

// markCorrupt 는 (볼륨, 위치)의 needle 이 아직 그 blob 의 현재 위치일 때만 손상 표시를 적는다 — 읽는 사이에 압축이 blob 을
// 다른 볼륨으로 옮겼으면 새 위치는 성할 수 있다. 새로 적었으면 true.
func (s *Store) markCorrupt(id BlobID, group uint32, volume uint32, needleStart int64) (bool, error) {
	s.dbw.Lock()
	res, err := s.db.Exec(`UPDATE blobs SET corrupt_at = ? WHERE blob_id = ? AND volume_id = ? AND offset = ?
		AND deleted_at IS NULL AND corrupt_at IS NULL`, time.Now().UnixMilli(), id.String(), volume, needleStart)
	s.dbw.Unlock()
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	s.hookMu.Lock()
	hook := s.onCorrupt
	s.hookMu.Unlock()
	if hook != nil {
		hook(id, group)
	}
	return true, nil
}

// VerifyMax 는 내주기 전 통째 검증을 하는 blob 크기 상한이다. 서버는 이보다 큰 새 blob 을 받지 않는다(spec 4.4절).
func (s *Store) VerifyMax() int64 { return s.opts.VerifyMax }

// Verifiable 은 내주기 전에 통째로 검증할 만큼 작은 blob 인지다.
func (b *Blob) Verifiable() bool { return b.Size <= b.store.opts.VerifyMax }

// ReadVerified 는 blob 전체를 읽어 CRC 를 확인한 뒤 [start, end) 를 준다. CRC 가 맞지 않거나 파일이 짧으면 손상 표시를
// 적고 ErrChecksum 을 돌려준다. 그 밖의 I/O 오류는 그대로 올린다(일시 오류로 멀쩡한 blob 을 손상으로 적지 않는다).
// VerifyMax 보다 크면 ErrUnverifiable.
func (b *Blob) ReadVerified(start, end int64) ([]byte, error) {
	if !b.Verifiable() {
		return nil, ErrUnverifiable
	}
	if start < 0 || end > b.Size || start > end {
		return nil, fmt.Errorf("범위 [%d, %d) 가 blob 크기 %d 를 벗어난다", start, end, b.Size)
	}
	buf := make([]byte, b.Size)
	ok, err := readFull(b.volume.f, buf, b.start)
	if err != nil {
		return nil, fmt.Errorf("blob %s 읽기: %w", b.ID, err)
	}
	if !ok || crc32.Checksum(buf, crcTable) != b.CRC32C {
		b.corrupted()
		return nil, fmt.Errorf("blob %s: %w", b.ID, ErrChecksum)
	}
	return buf[start:end], nil
}

// corrupted 는 이 blob 의 needle 에 손상 표시를 적는다(실패는 로그로 남길 일이 아니라 다음 검증·스크럽이 다시 잡는다).
func (b *Blob) corrupted() {
	b.store.markCorrupt(b.ID, b.Group, b.volume.id, b.start-headerSize(b.format))
}

// Verified 는 blob 전체를 읽으면서 끝에서 체크섬을 검증한다. 맞지 않으면 손상 표시를 적고 마지막 Read 가 ErrChecksum.
// 메모리에 담지 않으므로 큰 blob 에 쓴다 — 바이트가 이미 나간 뒤에야 손상을 안다.
func (b *Blob) Verified() io.Reader {
	return &crcReader{r: b.Range(0, b.Size), h: crc32.New(crcTable), want: b.CRC32C, onMismatch: b.corrupted}
}

// Locate 는 blob 데이터가 든 볼륨 파일 경로와 그 안의 데이터 시작 위치다(진단·손상 주입 테스트용).
func (s *Store) Locate(id BlobID) (path string, dataStart int64, err error) {
	var vol uint32
	var off int64
	var format int
	err = s.db.QueryRow(`SELECT volume_id, offset, format FROM blobs WHERE blob_id = ? AND deleted_at IS NULL`, id.String()).
		Scan(&vol, &off, &format)
	if err != nil {
		return "", 0, err
	}
	return volumePath(s.dir, vol), dataOffset(format, off), nil
}

// CorruptBlob 은 손상 표시된(아직 지워지지 않은) 사본이다 — 성한 사본으로 고칠 대상.
type CorruptBlob struct {
	BlobMeta
	Group uint32
}

// CorruptBlobs 는 손상 표시된 살아 있는 사본을 표시 순서대로 limit 개 준다.
func (s *Store) CorruptBlobs(limit int) ([]CorruptBlob, error) {
	rows, err := s.db.Query(`SELECT blob_id, group_id, length, crc32c, created_at, `+shardSelect+` FROM blobs
		WHERE corrupt_at IS NOT NULL AND deleted_at IS NULL ORDER BY corrupt_at, blob_id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CorruptBlob
	for rows.Next() {
		var id string
		var c CorruptBlob
		var created int64
		var sc shardCols
		if err := rows.Scan(append([]any{&id, &c.Group, &c.Size, &c.CRC32C, &created}, sc.dest()...)...); err != nil {
			return nil, err
		}
		if c.ID, err = ParseBlobID(id); err != nil {
			return nil, err
		}
		c.Shard = sc.shard()
		c.CreatedAt = time.UnixMilli(created)
		out = append(out, c)
	}
	return out, rows.Err()
}
