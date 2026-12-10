package store

import (
	"bytes"
	"database/sql"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// flipByte 는 볼륨 파일의 한 바이트를 뒤집는다.
func flipByte(t *testing.T, dir string, volume uint32, at int64) {
	t.Helper()
	f, err := os.OpenFile(volumePath(dir, volume), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b := make([]byte, 1)
	f.ReadAt(b, at)
	b[0] ^= 0xff
	f.WriteAt(b, at)
}

func TestScrubCleanStore(t *testing.T) {
	s := openT(t, t.TempDir(), Options{VolumeMax: 4096})
	putMany(t, s, 10)
	rep, err := s.Scrub(0)
	if err != nil || rep.Checked != 10 || rep.NewCorrupt != 0 || rep.Bytes != 10_000 {
		t.Fatalf("%+v %v", rep, err)
	}
}

func TestScrubFindsCorruptionAndRefusesToServeIt(t *testing.T) {
	cases := map[string]func(off, length int64) int64{
		"데이터":        func(off, length int64) int64 { return off + headerSize(formatCurrent) + length/2 },
		"헤더 blob id": func(off, length int64) int64 { return off + 6 },
		"CRC":        func(off, length int64) int64 { return off + headerSize(formatCurrent) + length },
		"헤더 조각 표시":   func(off, length int64) int64 { return off + 32 }, // v3 flags 바이트(통째 blob 0 → 0xff)
	}
	for name, where := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := openT(t, dir, Options{})
			ids, data := putMany(t, s, 3)
			victim := ids[1]
			var vol uint32
			var off, length int64
			s.db.QueryRow(`SELECT volume_id, offset, length FROM blobs WHERE blob_id = ?`, victim.String()).Scan(&vol, &off, &length)
			flipByte(t, dir, vol, where(off, length))

			rep, err := s.Scrub(0)
			if err != nil || rep.NewCorrupt != 1 {
				t.Fatalf("%+v %v", rep, err)
			}
			if _, err := s.Get(victim); !errors.Is(err, ErrCorruptBlob) {
				t.Fatalf("손상된 blob 을 내준다: %v", err)
			}
			for _, id := range []BlobID{ids[0], ids[2]} {
				if got := readAll(t, s, id); !bytes.Equal(got, data[id]) {
					t.Fatal("이웃 blob 이 영향을 받았다")
				}
			}
			st, _ := s.Stats()
			again, _ := s.Scrub(0)
			if st.CorruptBlobs != 1 || again.NewCorrupt != 0 || again.Checked != 2 {
				t.Fatalf("stats %+v, 재스크럽 %+v", st, again)
			}
		})
	}
}

// 2차 전에 만든 데이터 노드(v1 needle, user_version 0 의 data.db)도 기동하면서 따라오고, 그룹 1 로 읽힌다.
func TestMigratesV1Store(t *testing.T) {
	dir := t.TempDir()
	want := writeV1Store(t, dir, 3)

	s := openT(t, dir, Options{})
	for id, data := range want {
		if got := readAll(t, s, id); !bytes.Equal(got, data) {
			t.Fatal("마이그레이션 후 v1 needle 내용이 다르다")
		}
		b, _ := s.Get(id)
		if b.Group != legacyGroup || b.format != formatV1 {
			t.Fatalf("그룹 %d 형식 %d", b.Group, b.format)
		}
		b.Close()
	}
	if rep, err := s.Scrub(0); err != nil || rep.Checked != 3 || rep.NewCorrupt != 0 {
		t.Fatalf("v1 스크럽 %+v %v", rep, err)
	}
	// v1 볼륨 뒤에 v2 needle 을 이어 쓰고, 압축으로 섞인 형식을 옮겨도 그대로 읽힌다
	fresh := randBytes(t, 500)
	info, _ := s.Put(7, bytes.NewReader(fresh), 500)
	var first BlobID
	for id := range want {
		first = id
		break
	}
	s.Delete(first)
	delete(want, first)
	s.mu.Lock()
	s.rollover()
	s.mu.Unlock()
	if _, err := s.Compact(0.1); err != nil {
		t.Fatal(err)
	}
	want[info.ID] = fresh
	for id, data := range want {
		if got := readAll(t, s, id); !bytes.Equal(got, data) {
			t.Fatal("형식이 섞인 볼륨 압축 후 내용이 다르다")
		}
	}
	listed, _ := s.List(7, "", time.Now().Add(time.Second), 10)
	if len(listed) != 1 || listed[0].ID != info.ID {
		t.Fatalf("그룹 7 목록 %+v", listed)
	}
}

func TestRebuildIndexReadsBothFormats(t *testing.T) {
	dir := t.TempDir()
	want := writeV1Store(t, dir, 2)
	s, _, _ := Open(dir, Options{})
	fresh := randBytes(t, 300)
	info, _ := s.Put(9, bytes.NewReader(fresh), 300)
	want[info.ID] = fresh
	s.Close()
	os.Remove(dbPath(dir))

	rep, err := RebuildIndex(dir)
	if err != nil || rep.Blobs != 3 {
		t.Fatalf("%+v %v", rep, err)
	}
	s2 := openT(t, dir, Options{})
	for id, data := range want {
		if got := readAll(t, s2, id); !bytes.Equal(got, data) {
			t.Fatal("재구성 후 내용이 다르다")
		}
	}
	if b, _ := s2.Get(info.ID); b.Group != 9 {
		t.Fatalf("v2 needle 의 그룹을 잃었다: %d", b.Group)
	}
}

// writeV1Store 는 3차 전 데이터 노드가 남긴 모양 그대로(v1 needle + user_version 0 스키마) 만든다.
func writeV1Store(t *testing.T, dir string, n int) map[BlobID][]byte {
	t.Helper()
	os.MkdirAll(filepath.Join(dir, "volumes"), 0o755)
	vol, err := os.Create(volumePath(dir, 1))
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+dbPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	db.Exec(`CREATE TABLE volumes (volume_id INTEGER PRIMARY KEY, size INTEGER NOT NULL, sealed INTEGER NOT NULL DEFAULT 0);
		CREATE TABLE blobs (blob_id TEXT PRIMARY KEY, volume_id INTEGER NOT NULL, offset INTEGER NOT NULL,
			length INTEGER NOT NULL, crc32c INTEGER NOT NULL, created_at INTEGER NOT NULL, deleted_at INTEGER);`)
	want := map[BlobID][]byte{}
	var off int64
	for i := 0; i < n; i++ {
		data := randBytes(t, 400+i)
		id := NewBlobID()
		header := make([]byte, 28)
		binary.BigEndian.PutUint32(header[0:4], magicV1)
		copy(header[4:20], id[:])
		binary.BigEndian.PutUint64(header[20:28], uint64(len(data)))
		crc := crc32.Checksum(data, crcTable)
		vol.WriteAt(header, off)
		vol.WriteAt(data, off+28)
		vol.WriteAt(encodeFooter(formatV1, crc, int64(len(data))), off+28+int64(len(data)))
		db.Exec(`INSERT INTO blobs VALUES (?,?,?,?,?,?,NULL)`, id.String(), 1, off, len(data), crc, time.Now().UnixMilli())
		off += needleSize(formatV1, int64(len(data)))
		want[id] = data
	}
	db.Exec(`INSERT INTO volumes VALUES (1, ?, 0)`, off)
	vol.Close()
	db.Close()
	return want
}

func TestScrubThrottles(t *testing.T) {
	s := openT(t, t.TempDir(), Options{})
	b := randBytes(t, 512<<10)
	s.Put(1, bytes.NewReader(b), int64(len(b)))
	start := time.Now()
	if _, err := s.Scrub(1 << 20); err != nil { // 1 MiB/s 로 512 KiB → 약 0.5초
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 400*time.Millisecond {
		t.Fatalf("속도 제한이 안 걸렸다: %v", elapsed)
	}
}

func TestScrubConcurrentWithCompaction(t *testing.T) {
	s := openT(t, t.TempDir(), Options{VolumeMax: 4096})
	ids, _ := putMany(t, s, 30)
	for i, id := range ids {
		if i%2 == 0 {
			s.Delete(id)
		}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	var scrubErr, compactErr error
	var rep ScrubReport
	go func() { defer wg.Done(); rep, scrubErr = s.Scrub(0) }()
	go func() { defer wg.Done(); _, compactErr = s.Compact(0.3) }()
	wg.Wait()
	if scrubErr != nil || compactErr != nil || rep.NewCorrupt != 0 {
		t.Fatalf("scrub %+v %v, compact %v", rep, scrubErr, compactErr)
	}
}
