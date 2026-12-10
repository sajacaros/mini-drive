package store

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// RebuildReport 는 RebuildIndex 결과다.
type RebuildReport struct {
	Volumes     int
	Blobs       int
	Corrupt     int   // 체크섬이 맞지 않아 매핑에서 뺀 needle 수
	TailBytes   int64 // 볼륨 끝에서 needle 로 읽히지 않아 무시한 바이트
	Shards      int   // 조각 정보까지 되살린 소거 코드 조각 수(v3 needle)
	DeletesLost bool  // 삭제 표시는 data.db 에만 있어 되살리지 못한다(2차 GC 가 고아로 처리)
}

// RebuildIndex 는 data.db 를 버리고 볼륨 파일을 앞에서부터 읽어 매핑을 다시 만든다.
// Store 가 열려 있지 않을 때만 부른다. 삭제 표시는 복구되지 않는다 — 지웠던 blob 이 되살아나지만,
// 어느 객체도 가리키지 않으므로 2차 GC 가 고아로 치운다.
func RebuildIndex(dir string) (RebuildReport, error) {
	rep := RebuildReport{DeletesLost: true}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(dbPath(dir) + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return rep, err
		}
	}
	ids, err := listVolumes(dir)
	if err != nil {
		return rep, err
	}
	db, err := openDB(dbPath(dir))
	if err != nil {
		return rep, err
	}
	defer db.Close()

	now := time.Now().UnixMilli()
	for i, vid := range ids {
		tx, err := db.Begin()
		if err != nil {
			return rep, err
		}
		end, blobs, corrupt, tail, err := scanVolume(volumePath(dir, vid), func(h needleHeader, off int64, crc uint32) error {
			// v3 needle 은 조각 정보(번호·원래 크기·부호)까지 되살린다. v1·v2 조각은 헤더에 없어 통째 blob 으로 보인다.
			if h.shard != nil {
				rep.Shards++
			}
			index, logical, k, m := shardColumns(h.shard)
			_, err := tx.Exec(`INSERT OR REPLACE INTO blobs(blob_id, group_id, format, volume_id, offset, length, crc32c, created_at,
				shard_index, logical_size, data_shards, parity_shards)
				VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`, h.id.String(), h.group, h.format, vid, off, h.length, crc, now,
				index, logical, k, m)
			return err
		})
		if err != nil {
			tx.Rollback()
			return rep, fmt.Errorf("볼륨 %d: %w", vid, err)
		}
		sealed := 0
		if i < len(ids)-1 {
			sealed = 1
		}
		if _, err := tx.Exec(`INSERT INTO volumes(volume_id, size, sealed) VALUES (?,?,?)`, vid, end, sealed); err != nil {
			tx.Rollback()
			return rep, err
		}
		if err := tx.Commit(); err != nil {
			return rep, err
		}
		rep.Volumes++
		rep.Blobs += blobs
		rep.Corrupt += corrupt
		rep.TailBytes += tail
	}
	return rep, nil
}

func listVolumes(dir string) ([]uint32, error) {
	ents, err := os.ReadDir(filepath.Join(dir, "volumes"))
	if err != nil {
		return nil, err
	}
	var ids []uint32
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".dat")
		if !ok {
			continue
		}
		n, err := strconv.ParseUint(name, 10, 32)
		if err != nil {
			continue
		}
		ids = append(ids, uint32(n))
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}

// scanVolume 은 needle 을 차례로 읽어 온전한 것마다 fn 을 부른다. 반환하는 end 는 마지막으로 온전히
// 읽힌 needle 의 끝(체크섬이 틀린 needle 도 길이는 믿을 수 있으면 건너뛰고 계속 읽는다).
func scanVolume(path string, fn func(h needleHeader, off int64, crc uint32) error) (end int64, blobs, corrupt int, tail int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0, 0, 0, 0, err
	}
	fileSize := st.Size()
	hdr := make([]byte, maxHeaderSize)
	footer := make([]byte, needleFooterSize)
	var off int64
	for off < fileSize {
		// 끝 근처의 v1 needle 은 maxHeaderSize 를 다 못 읽을 수 있다 — 읽은 만큼으로 판정한다.
		read, _ := f.ReadAt(hdr, off)
		h, herr := decodeHeader(hdr[:read])
		if herr != nil || off+needleSize(h.format, h.length) > fileSize {
			break // 쓰다 만 꼬리
		}
		sum := crc32.New(crcTable)
		if _, err := io.Copy(sum, io.NewSectionReader(f, dataOffset(h.format, off), h.length)); err != nil {
			return 0, 0, 0, 0, err
		}
		if _, err := f.ReadAt(footer, dataOffset(h.format, off)+h.length); err != nil {
			break
		}
		stored := binary.BigEndian.Uint32(footer)
		if stored == sum.Sum32() {
			if err := fn(h, off, stored); err != nil {
				return 0, 0, 0, 0, err
			}
			blobs++
		} else {
			corrupt++
		}
		off += needleSize(h.format, h.length)
	}
	return off, blobs, corrupt, fileSize - off, nil
}
