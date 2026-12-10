package store

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func randBytes(t testing.TB, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func openT(t *testing.T, dir string, opts Options) *Store {
	t.Helper()
	s, _, err := Open(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func readAll(t *testing.T, s *Store, id BlobID) []byte {
	t.Helper()
	b, err := s.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	data, err := io.ReadAll(b.Verified())
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestNeedleSizeAligned(t *testing.T) {
	for _, n := range []int64{0, 1, 3, 4, 5, 8, 1000, 1 << 20} {
		got := needleSize(formatCurrent, n)
		if got%needleAlign != 0 || got < headerSize(formatCurrent)+n+needleFooterSize || got >= headerSize(formatCurrent)+n+needleFooterSize+needleAlign {
			t.Errorf("needleSize(%d)=%d", n, got)
		}
	}
}

func TestBlobIDRoundTrip(t *testing.T) {
	id := NewBlobID()
	got, err := ParseBlobID(id.String())
	if err != nil || got != id {
		t.Fatalf("round trip: %v %v", got, err)
	}
	if _, err := ParseBlobID("not-a-uuid"); err == nil {
		t.Fatal("잘못된 id 를 받아들였다")
	}
}

func TestPutGetRangeDelete(t *testing.T) {
	s := openT(t, t.TempDir(), Options{})
	// 메모리 스풀·파일 스풀 양쪽과 빈 blob
	for _, size := range []int{0, 1, 4096, 9 << 20} {
		data := randBytes(t, size)
		info, err := s.Put(1, bytes.NewReader(data), int64(size))
		if err != nil {
			t.Fatal(err)
		}
		if info.Size != int64(size) {
			t.Fatalf("size %d != %d", info.Size, size)
		}
		if got := readAll(t, s, info.ID); !bytes.Equal(got, data) {
			t.Fatalf("size %d: 내용이 다르다", size)
		}
		if size > 10 {
			b, _ := s.Get(info.ID)
			part, _ := io.ReadAll(b.Range(3, 10))
			if !bytes.Equal(part, data[3:10]) {
				t.Fatal("Range 내용이 다르다")
			}
		}
		if err := s.Delete(info.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Get(info.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("삭제 후 Get: %v", err)
		}
	}
	if err := s.Delete(NewBlobID()); err != nil {
		t.Fatalf("없는 blob 삭제는 오류가 아니다: %v", err)
	}
}

func TestShortBodyRejected(t *testing.T) {
	s := openT(t, t.TempDir(), Options{MemSpool: 16})
	for _, size := range []int64{10, 100} { // 메모리·파일 스풀
		_, err := s.Put(1, bytes.NewReader(make([]byte, size-1)), size)
		if !errors.Is(err, ErrShortBody) {
			t.Fatalf("size %d: %v", size, err)
		}
	}
	if _, err := s.Put(1, bytes.NewReader(nil), 1<<40); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("too large: %v", err)
	}
}

func TestVolumeRolloverAndReopen(t *testing.T) {
	dir := t.TempDir()
	s, _, err := Open(dir, Options{VolumeMax: 4096})
	if err != nil {
		t.Fatal(err)
	}
	want := map[BlobID][]byte{}
	for i := 0; i < 20; i++ {
		data := randBytes(t, 1000)
		info, err := s.Put(1, bytes.NewReader(data), 1000)
		if err != nil {
			t.Fatal(err)
		}
		want[info.ID] = data
	}
	// 볼륨보다 큰 blob 도 혼자 한 볼륨을 차지하며 들어간다
	big := randBytes(t, 10000)
	info, err := s.Put(1, bytes.NewReader(big), int64(len(big)))
	if err != nil {
		t.Fatal(err)
	}
	want[info.ID] = big
	s.Close()

	vols, _ := listVolumes(dir)
	if len(vols) < 5 {
		t.Fatalf("볼륨이 나뉘지 않았다: %v", vols)
	}
	s = openT(t, dir, Options{VolumeMax: 4096})
	for id, data := range want {
		if got := readAll(t, s, id); !bytes.Equal(got, data) {
			t.Fatalf("%s: 재기동 후 내용이 다르다", id)
		}
	}
}

func TestConcurrentPuts(t *testing.T) {
	s := openT(t, t.TempDir(), Options{VolumeMax: 1 << 20})
	const n = 64
	var wg sync.WaitGroup
	var mu sync.Mutex
	want := map[BlobID][]byte{}
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			data := randBytes(t, 1000+i*997)
			info, err := s.Put(1, bytes.NewReader(data), int64(len(data)))
			if err != nil {
				errs <- err
				return
			}
			mu.Lock()
			want[info.ID] = data
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	for id, data := range want {
		if got := readAll(t, s, id); !bytes.Equal(got, data) {
			t.Fatalf("%s: 내용이 다르다", id)
		}
	}
}

// 이어 붙인 뒤 매핑 커밋 전에 죽은 상황: 볼륨 끝에 매핑 없는 꼬리가 남는다.
func TestTailTruncatedOnOpen(t *testing.T) {
	dir := t.TempDir()
	s, _, _ := Open(dir, Options{})
	data := randBytes(t, 500)
	info, _ := s.Put(1, bytes.NewReader(data), 500)
	s.Close()

	f, _ := os.OpenFile(volumePath(dir, 1), os.O_WRONLY|os.O_APPEND, 0)
	f.Write(randBytes(t, 333))
	f.Close()

	s2, rep, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if rep.TruncatedBytes != 333 {
		t.Fatalf("잘라 낸 바이트 %d", rep.TruncatedBytes)
	}
	if got := readAll(t, s2, info.ID); !bytes.Equal(got, data) {
		t.Fatal("기존 blob 이 상했다")
	}
	more := randBytes(t, 100)
	info2, err := s2.Put(1, bytes.NewReader(more), 100)
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, s2, info2.ID); !bytes.Equal(got, more) {
		t.Fatal("꼬리 정리 뒤 쓴 blob 이 다르다")
	}
}

func TestChecksumDetectsCorruption(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, Options{})
	data := randBytes(t, 1000)
	info, _ := s.Put(1, bytes.NewReader(data), 1000)

	f, _ := os.OpenFile(volumePath(dir, 1), os.O_WRONLY, 0)
	f.WriteAt([]byte{data[500] ^ 0xff}, headerSize(formatCurrent)+500)
	f.Close()

	b, _ := s.Get(info.ID)
	if _, err := io.ReadAll(b.Verified()); !errors.Is(err, ErrChecksum) {
		t.Fatalf("손상을 못 잡았다: %v", err)
	}
}

func TestRebuildIndex(t *testing.T) {
	dir := t.TempDir()
	s, _, _ := Open(dir, Options{VolumeMax: 4096})
	want := map[BlobID][]byte{}
	for i := 0; i < 12; i++ {
		data := randBytes(t, 700+i)
		info, _ := s.Put(1, bytes.NewReader(data), int64(len(data)))
		want[info.ID] = data
	}
	s.Close()
	// 마지막 볼륨에 쓰다 만 꼬리를 남긴다
	vols, _ := listVolumes(dir)
	last := volumePath(dir, vols[len(vols)-1])
	f, _ := os.OpenFile(last, os.O_WRONLY|os.O_APPEND, 0)
	f.Write([]byte("garbage!"))
	f.Close()
	os.Remove(filepath.Join(dir, "data.db"))

	rep, err := RebuildIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blobs != len(want) || rep.Corrupt != 0 || rep.TailBytes != 8 {
		t.Fatalf("report %+v", rep)
	}
	s2 := openT(t, dir, Options{VolumeMax: 4096})
	for id, data := range want {
		if got := readAll(t, s2, id); !bytes.Equal(got, data) {
			t.Fatalf("%s: 재구성 후 내용이 다르다", id)
		}
	}
	// 재구성 뒤에도 이어 쓸 수 있다
	if _, err := s2.Put(1, bytes.NewReader([]byte("after")), 5); err != nil {
		t.Fatal(err)
	}
}
