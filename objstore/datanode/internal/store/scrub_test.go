package store

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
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
		"데이터":        func(off, length int64) int64 { return off + needleHeaderSize + length/2 },
		"헤더 blob id": func(off, length int64) int64 { return off + 6 },
		"CRC":        func(off, length int64) int64 { return off + needleHeaderSize + length },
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

// 2차 전에 만든 data.db(corrupt_at 없음, user_version 0)도 기동하면서 따라온다.
func TestMigratesOldDataDB(t *testing.T) {
	dir := t.TempDir()
	s, _, _ := Open(dir, Options{})
	ids, data := putMany(t, s, 2)
	s.Close()

	db, err := sql.Open("sqlite", "file:"+dbPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE blobs DROP COLUMN corrupt_at; PRAGMA user_version = 0`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s2 := openT(t, dir, Options{})
	for _, id := range ids {
		if got := readAll(t, s2, id); !bytes.Equal(got, data[id]) {
			t.Fatal("마이그레이션 후 내용이 다르다")
		}
	}
	if rep, err := s2.Scrub(0); err != nil || rep.Checked != 2 {
		t.Fatalf("%+v %v", rep, err)
	}
}

func TestScrubThrottles(t *testing.T) {
	s := openT(t, t.TempDir(), Options{})
	b := randBytes(t, 512<<10)
	s.Put(bytes.NewReader(b), int64(len(b)))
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
