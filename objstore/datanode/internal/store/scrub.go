package store

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"time"
)

// ScrubReport 는 스크럽 한 번의 결과다.
type ScrubReport struct {
	Checked    int   `json:"checked"`
	Bytes      int64 `json:"bytes"`
	NewCorrupt int   `json:"new_corrupt"`
}

const scrubPage = 500

// Scrub 은 살아 있는 needle 을 처음부터 끝까지 다시 읽어 헤더(magic·blob id·길이)와 CRC 를 확인한다
// (spec/objstore-design.md 5.4절). 읽기 경로는 blob 전체를 읽을 때만 CRC 를 보므로, 아무도 읽지 않는
// 데이터의 손상은 이걸로만 드러난다. 손상된 blob 은 corrupt_at 을 적어 더는 내주지 않는다.
//
// bytesPerSecond 가 0 보다 크면 그 속도를 넘지 않게 쉬어 가며 읽는다 — 업로드·다운로드와 디스크를 나눠 쓴다.
// 압축과 동시에 돌아도 된다(Get 이 볼륨 참조 수를 잡는다).
func (s *Store) Scrub(bytesPerSecond int64) (ScrubReport, error) {
	var rep ScrubReport
	started := time.Now()
	after := ""
	for {
		ids, err := s.scrubBatch(after)
		if err != nil {
			return rep, err
		}
		if len(ids) == 0 {
			return rep, nil
		}
		for _, id := range ids {
			v, err := s.verifyNeedle(id)
			if err != nil {
				return rep, err
			}
			rep.Checked++
			rep.Bytes += v.size
			if !v.ok {
				marked, err := s.markCorrupt(id, v.group, v.volume, v.needleStart)
				if err != nil {
					return rep, err
				}
				if marked {
					rep.NewCorrupt++
				}
			}
			throttle(started, rep.Bytes, bytesPerSecond)
		}
		after = ids[len(ids)-1].String()
	}
}

func (s *Store) scrubBatch(after string) ([]BlobID, error) {
	rows, err := s.db.Query(`SELECT blob_id FROM blobs
		WHERE deleted_at IS NULL AND corrupt_at IS NULL AND blob_id > ? ORDER BY blob_id LIMIT ?`, after, scrubPage)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []BlobID
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		id, err := ParseBlobID(raw)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// needleCheck 는 needle 하나를 검사한 결과다. 손상이면 그 needle 의 위치에 표시한다(그 사이 압축이 옮겼으면 표시하지 않는다).
type needleCheck struct {
	size        int64
	ok          bool
	group       uint32
	volume      uint32
	needleStart int64
}

// verifyNeedle 은 needle 하나를 통째로 읽어 온전한지 본다. 그 사이 지워졌으면 온전한 것으로 친다.
func (s *Store) verifyNeedle(id BlobID) (needleCheck, error) {
	b, err := s.Get(id)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrCorruptBlob) {
		return needleCheck{ok: true}, nil
	}
	if err != nil {
		return needleCheck{}, fmt.Errorf("blob %s: %w", id, err)
	}
	defer b.Close()
	f := b.volume.f
	needleStart := b.start - headerSize(b.format)
	c := needleCheck{size: b.Size, group: b.Group, volume: b.volume.id, needleStart: needleStart}

	header := make([]byte, headerSize(b.format))
	if ok, err := readFull(f, header, needleStart); !ok || err != nil {
		c.ok = ok
		return c, err
	}
	h, err := decodeHeader(header)
	if err != nil || h.format != b.format || h.id != id || h.length != b.Size || h.group != b.Group {
		return c, nil
	}
	if h.format >= formatV3 && !sameShard(h.shard, b.Shard) {
		return c, nil // 헤더의 조각 정보가 매핑과 다르다
	}
	sum := crc32.New(crcTable)
	n, err := io.Copy(sum, b.Range(0, b.Size))
	if err != nil {
		return c, fmt.Errorf("blob %s 읽기: %w", id, err)
	}
	if n != b.Size {
		return c, nil // 파일이 잘렸다
	}
	footer := make([]byte, needleFooterSize)
	if ok, err := readFull(f, footer, b.start+b.Size); !ok || err != nil {
		c.ok = ok
		return c, err
	}
	stored := binary.BigEndian.Uint32(footer)
	c.ok = stored == b.CRC32C && sum.Sum32() == b.CRC32C
	return c, nil
}

// readFull 은 off 에서 len(buf) 를 읽는다. 파일이 짧으면 손상(false), 그 밖의 I/O 오류는 그대로 올린다 —
// 일시적인 오류로 멀쩡한 blob 을 손상으로 적으면 다시는 읽을 수 없기 때문이다.
func readFull(f io.ReaderAt, buf []byte, off int64) (bool, error) {
	_, err := f.ReadAt(buf, off)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return false, nil
	}
	return err == nil, err
}

// throttle 은 지금까지 읽은 양이 허용 속도를 넘었으면 그만큼 쉰다.
func throttle(started time.Time, bytes, bytesPerSecond int64) {
	if bytesPerSecond <= 0 {
		return
	}
	due := time.Duration(float64(bytes) / float64(bytesPerSecond) * float64(time.Second))
	if wait := due - time.Since(started); wait > 0 {
		time.Sleep(wait)
	}
}

func sameShard(a, b *Shard) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
