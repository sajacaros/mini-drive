package store

import (
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"time"
)

// ScrubReport 는 스크럽 한 번의 결과다.
type ScrubReport struct {
	Checked    int   `json:"checked"`     // 온전함을 확인한 blob 수(파일 체크섬이 맞은 봉인 볼륨의 blob 포함)
	Bytes      int64 `json:"bytes"`       // 디스크에서 읽은 바이트
	NewCorrupt int   `json:"new_corrupt"` // 이번에 새로 손상 표시한 blob
	// 봉인 볼륨: 파일 체크섬이 맞아 한 번에 끝낸 것 / 맞지 않아 needle 마다 본 것 / 체크섬이 없어(이 기능 전에 봉인됐거나
	// 봉인 직후 계산 전에 죽음) needle 마다 보고 체크섬을 채운 것
	FastVolumes       int `json:"fast_volumes"`
	MismatchVolumes   int `json:"mismatch_volumes"`
	BackfilledVolumes int `json:"backfilled_volumes"`
}

const scrubPage = 500

// Scrub 은 볼륨마다 데이터가 온전한지 확인한다(spec/objstore-design.md 5.4절). 읽기 경로는 읽히는 blob 만 검증하므로
// 아무도 읽지 않는 데이터의 손상은 이걸로만 드러난다.
//
//   - 봉인 볼륨(교재 그림 20 의 "읽기 전용 파일 + 파일 전체 체크섬"): 파일을 처음부터 끝까지 한 번 읽어 봉인 때 적어 둔
//     파일 CRC32C 와 비교한다. 맞으면 끝 — needle 마다 매핑을 찾고 헤더를 대조하는 일을 건너뛴다. 다르면(또는 체크섬이
//     없으면) needle 마다 헤더·CRC 를 확인해 어느 blob 이 망가졌는지 찾고, 방금 계산한 파일 CRC 를 새 기준으로 적는다
//     (망가진 blob 은 손상 표시가 남아 수리되므로, 다음 스크럽은 다시 한 번에 끝난다).
//   - 쓰기 볼륨: 아직 자라는 파일이라 파일 체크섬이 없다 — needle 마다 본다.
//
// 손상된 blob 은 corrupt_at 을 적어 더는 내주지 않고 훅으로 수리를 깨운다. bytesPerSecond 가 0 보다 크면 그 속도를 넘지
// 않게 쉬어 가며 읽는다(파일 체크섬과 needle 검사를 합쳐서) — 업로드·다운로드와 디스크를 나눠 쓴다. 압축과 동시에 돌아도
// 된다(볼륨 참조 수를 잡는다).
func (s *Store) Scrub(bytesPerSecond int64) (ScrubReport, error) {
	var rep ScrubReport
	pace := &readPace{started: time.Now(), rate: bytesPerSecond}
	vols, err := s.volumeRows()
	if err != nil {
		return rep, err
	}
	for _, v := range vols {
		if s.isClosing() {
			return rep, ErrClosed
		}
		if err := s.scrubVolume(v, pace, &rep); err != nil {
			return rep, fmt.Errorf("볼륨 %d: %w", v.id, err)
		}
	}
	return rep, nil
}

type volumeRow struct {
	id      uint32
	size    int64
	sealed  bool
	fileCRC sql.NullInt64
}

func (s *Store) volumeRows() ([]volumeRow, error) {
	rows, err := s.db.Query(`SELECT volume_id, size, sealed, file_crc32c FROM volumes ORDER BY volume_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []volumeRow
	for rows.Next() {
		var v volumeRow
		var sealed int
		if err := rows.Scan(&v.id, &v.size, &sealed, &v.fileCRC); err != nil {
			return nil, err
		}
		v.sealed = sealed != 0
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) scrubVolume(v volumeRow, pace *readPace, rep *ScrubReport) error {
	if !v.sealed {
		_, err := s.verifyVolumeNeedles(v.id, pace, rep)
		return err
	}
	sum, err := s.fileChecksum(v.id, v.size, pace)
	if errors.Is(err, errRetired) {
		return nil // 압축이 은퇴시켰다 — 살아 있던 needle 은 새 볼륨에서 본다
	}
	if err != nil {
		return err
	}
	rep.Bytes += v.size
	if v.fileCRC.Valid && sum.complete && uint32(v.fileCRC.Int64) == sum.crc {
		n, err := s.liveBlobCount(v.id)
		rep.Checked += n
		rep.FastVolumes++
		return err
	}
	if v.fileCRC.Valid {
		rep.MismatchVolumes++
	} else {
		rep.BackfilledVolumes++
	}
	if _, err := s.verifyVolumeNeedles(v.id, pace, rep); err != nil {
		return err
	}
	if !sum.complete {
		return nil // 파일이 매핑보다 짧다 — 기준으로 삼지 않는다(뒤쪽 needle 은 방금 손상으로 표시됐다)
	}
	return s.setFileChecksum(v.id, sum.crc)
}

// baselineVolume 은 봉인한 볼륨의 파일 체크섬을 처음 적는다(봉인 직후 뒤에서 돈다). 파일 CRC 를 먼저 계산하고 needle 마다
// 확인한 뒤 적는다 — 쓰기 볼륨으로 열려 있던 동안(며칠일 수도 있다) 생긴 손상을 기준에 묻어 버리지 않으려고.
func (s *Store) baselineVolume(id uint32) error {
	var size int64
	var sealed int
	if err := s.db.QueryRow(`SELECT size, sealed FROM volumes WHERE volume_id = ?`, id).Scan(&size, &sealed); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	pace := &readPace{started: time.Now(), rate: s.opts.SealChecksumRate}
	sum, err := s.fileChecksum(id, size, pace)
	if errors.Is(err, errRetired) {
		return nil
	}
	if err != nil {
		return err
	}
	var rep ScrubReport
	if _, err := s.verifyVolumeNeedles(id, pace, &rep); err != nil {
		return err
	}
	if !sum.complete {
		return nil
	}
	return s.setFileChecksum(id, sum.crc)
}

func (s *Store) setFileChecksum(id uint32, crc uint32) error {
	s.dbw.Lock()
	defer s.dbw.Unlock()
	_, err := s.db.Exec(`UPDATE volumes SET file_crc32c = ? WHERE volume_id = ? AND sealed = 1`, crc, id)
	return err
}

func (s *Store) liveBlobCount(id uint32) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM blobs WHERE volume_id = ? AND deleted_at IS NULL AND corrupt_at IS NULL`, id).
		Scan(&n)
	return n, err
}

// FileChecksum 은 봉인 볼륨에 적힌 파일 체크섬이다(없으면 false — 진단·테스트용).
func (s *Store) FileChecksum(id uint32) (uint32, bool, error) {
	var crc sql.NullInt64
	err := s.db.QueryRow(`SELECT file_crc32c FROM volumes WHERE volume_id = ?`, id).Scan(&crc)
	return uint32(crc.Int64), crc.Valid, err
}

type fileSum struct {
	crc      uint32
	complete bool // 파일이 size 만큼 있었다
}

const fileChecksumChunk = 1 << 20

// fileChecksum 은 볼륨 파일 [0, size) 의 CRC32C 를 차례로 읽어 계산한다. 은퇴한 볼륨이면 errRetired.
func (s *Store) fileChecksum(id uint32, size int64, pace *readPace) (fileSum, error) {
	h, err := s.handles.acquire(id)
	if err != nil {
		return fileSum{}, err
	}
	defer s.handles.release(h)
	buf := make([]byte, fileChecksumChunk)
	var crc uint32
	for off := int64(0); off < size; {
		if s.isClosing() {
			return fileSum{}, ErrClosed
		}
		n := min(int64(len(buf)), size-off)
		got, err := h.f.ReadAt(buf[:n], off)
		crc = crc32.Update(crc, crcTable, buf[:got])
		pace.add(int64(got))
		if errors.Is(err, io.EOF) || (err == nil && int64(got) < n) {
			return fileSum{crc: crc}, nil // 파일이 짧다
		}
		if err != nil {
			return fileSum{}, err
		}
		off += n
	}
	return fileSum{crc: crc, complete: true}, nil
}

// verifyVolumeNeedles 는 볼륨의 살아 있는(손상 표시 안 된) needle 을 위치 순으로 하나씩 확인하고, 손상이면 표시한다.
func (s *Store) verifyVolumeNeedles(volume uint32, pace *readPace, rep *ScrubReport) (int, error) {
	newCorrupt := 0
	after := int64(-1)
	for {
		if s.isClosing() {
			return newCorrupt, ErrClosed
		}
		ids, last, err := s.needlePage(volume, after)
		if err != nil || len(ids) == 0 {
			return newCorrupt, err
		}
		for _, id := range ids {
			v, err := s.verifyNeedle(id)
			if err != nil {
				return newCorrupt, err
			}
			rep.Checked++
			rep.Bytes += v.size
			if !v.ok {
				marked, err := s.markCorrupt(id, v.group, v.volume, v.needleStart)
				if err != nil {
					return newCorrupt, err
				}
				if marked {
					rep.NewCorrupt++
					newCorrupt++
				}
			}
			pace.add(v.size)
		}
		after = last
	}
}

func (s *Store) needlePage(volume uint32, after int64) ([]BlobID, int64, error) {
	rows, err := s.db.Query(`SELECT blob_id, offset FROM blobs
		WHERE volume_id = ? AND deleted_at IS NULL AND corrupt_at IS NULL AND offset > ? ORDER BY offset LIMIT ?`,
		volume, after, scrubPage)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var ids []BlobID
	last := after
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw, &last); err != nil {
			return nil, 0, err
		}
		id, err := ParseBlobID(raw)
		if err != nil {
			return nil, 0, err
		}
		ids = append(ids, id)
	}
	return ids, last, rows.Err()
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

// readPace 는 읽은 양이 허용 속도(초당 바이트, 0 이면 제한 없음)를 넘었으면 그만큼 쉬게 한다.
type readPace struct {
	started time.Time
	bytes   int64
	rate    int64
}

func (p *readPace) add(n int64) {
	p.bytes += n
	if p.rate <= 0 {
		return
	}
	due := time.Duration(float64(p.bytes) / float64(p.rate) * float64(time.Second))
	if wait := due - time.Since(p.started); wait > 0 {
		time.Sleep(wait)
	}
}

func sameShard(a, b *Shard) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
