package store

import (
	"bytes"
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"time"
)

// putMany 는 1000 바이트 blob n 개를 넣는다(VolumeMax 4096 이면 볼륨당 3~4개).
func putMany(t *testing.T, s *Store, n int) ([]BlobID, map[BlobID][]byte) {
	t.Helper()
	var ids []BlobID
	data := map[BlobID][]byte{}
	for i := 0; i < n; i++ {
		b := randBytes(t, 1000)
		info, err := s.Put(1, bytes.NewReader(b), int64(len(b)))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, info.ID)
		data[info.ID] = b
	}
	return ids, data
}

func TestListPaginatesAndSkipsDeletedAndFresh(t *testing.T) {
	s := openT(t, t.TempDir(), Options{})
	ids, _ := putMany(t, s, 5)
	s.Delete(ids[0])

	all, err := s.List(1, "", time.Now().Add(time.Second), 1000)
	if err != nil || len(all) != 4 {
		t.Fatalf("삭제 제외 목록 %d, %v", len(all), err)
	}
	first, _ := s.List(1, "", time.Now().Add(time.Second), 2)
	rest, _ := s.List(1, first[1].ID.String(), time.Now().Add(time.Second), 1000)
	if len(first) != 2 || len(rest) != 2 || rest[0].ID.String() <= first[1].ID.String() {
		t.Fatalf("페이지: %d + %d", len(first), len(rest))
	}
	if fresh, _ := s.List(1, "", time.Now().Add(-time.Hour), 1000); len(fresh) != 0 {
		t.Fatalf("created_before 이후 blob 이 나왔다: %d", len(fresh))
	}
}

func TestCompactReclaimsGarbageAndKeepsLiveBlobs(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, Options{VolumeMax: 4096})
	ids, data := putMany(t, s, 24)
	for i, id := range ids {
		if i%3 != 0 { // 2/3 를 지운다
			s.Delete(id)
		}
	}
	before, _ := s.Stats()
	volsBefore, _ := listVolumes(dir)

	rep, err := s.Compact(0.5)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := s.Stats()
	volsAfter, _ := listVolumes(dir)
	if rep.Volumes == 0 || rep.ReclaimedBytes <= 0 || after.Bytes >= before.Bytes || len(volsAfter) >= len(volsBefore) {
		t.Fatalf("회수 안 됨: %+v, bytes %d→%d, 볼륨 %d→%d", rep, before.Bytes, after.Bytes, len(volsBefore), len(volsAfter))
	}
	// 쓰기 볼륨(봉인 전)은 압축하지 않으므로 거기 있는 삭제 표시는 남는다
	if after.LiveBlobs != 8 || after.DeletedBlobs >= before.DeletedBlobs {
		t.Fatalf("압축 전 %+v, 후 %+v", before, after)
	}
	for i, id := range ids {
		_, err := s.Get(id)
		if i%3 == 0 {
			if got := readAll(t, s, id); !bytes.Equal(got, data[id]) {
				t.Fatalf("살아 있는 blob 이 바뀌었다")
			}
		} else if !errors.Is(err, ErrNotFound) {
			t.Fatalf("지운 blob: %v", err)
		}
	}

	// 재기동·매핑 재구성 뒤에도 그대로다
	s.Close()
	s2 := openT(t, dir, Options{VolumeMax: 4096})
	for i, id := range ids {
		if i%3 == 0 {
			if got := readAll(t, s2, id); !bytes.Equal(got, data[id]) {
				t.Fatalf("재기동 후 내용이 다르다")
			}
		}
	}
}

// 이 파일의 압축 테스트 중 "먼저 쓴 볼륨이 봉인돼 있다"에 기대는 것은 쓰기 볼륨 하나(WriteVolumes: 1)로 돈다 —
// 쓰기 볼륨이 여럿이면 거의 찬 볼륨이 다른 볼륨에 자리가 필요할 때까지 열려 있다(spec 3-5절).
func TestCompactWaitsForReadersBeforeDeletingFile(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, Options{VolumeMax: 4096, WriteVolumes: 1})
	ids, data := putMany(t, s, 8)
	for _, id := range ids[1:4] {
		s.Delete(id)
	}
	reader, err := s.Get(ids[0]) // 첫 볼륨을 읽는 중
	if err != nil {
		t.Fatal(err)
	}
	oldVolume := volumePath(dir, reader.volume.id)

	if _, err := s.Compact(0.3); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldVolume); err != nil {
		t.Fatalf("읽는 중인 볼륨 파일이 지워졌다: %v", err)
	}
	got, err := io.ReadAll(reader.Verified())
	if err != nil || !bytes.Equal(got, data[ids[0]]) {
		t.Fatalf("압축 중 읽기 실패: %v", err)
	}
	reader.Close()
	if _, err := os.Stat(oldVolume); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("마지막 읽기가 끝났는데 옛 볼륨이 남았다: %v", err)
	}
	// 새 위치에서 읽힌다
	if got := readAll(t, s, ids[0]); !bytes.Equal(got, data[ids[0]]) {
		t.Fatal("옮긴 blob 내용이 다르다")
	}
}

func TestCompactConcurrentWithPutsAndReads(t *testing.T) {
	s := openT(t, t.TempDir(), Options{VolumeMax: 8192})
	ids, data := putMany(t, s, 40)
	for i, id := range ids {
		if i%2 == 0 {
			s.Delete(id)
			delete(data, id)
		}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	errs := make(chan error, 100)
	for g := 0; g < 4; g++ {
		wg.Add(2)
		go func() { // 쓰기
			defer wg.Done()
			for i := 0; i < 10; i++ {
				b := randBytes(t, 700)
				info, err := s.Put(1, bytes.NewReader(b), 700)
				if err != nil {
					errs <- err
					return
				}
				mu.Lock()
				data[info.ID] = b
				mu.Unlock()
			}
		}()
		go func() { // 읽기
			defer wg.Done()
			for i := 0; i < 20; i++ {
				id := ids[1+2*(i%20)]
				b, err := s.Get(id)
				if err != nil {
					errs <- err
					return
				}
				if _, err := io.ReadAll(b.Verified()); err != nil {
					errs <- err
				}
				b.Close()
			}
		}()
	}
	for i := 0; i < 3; i++ {
		if _, err := s.Compact(0.3); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	for id, want := range data {
		if got := readAll(t, s, id); !bytes.Equal(got, want) {
			t.Fatalf("%s: 동시 압축 후 내용이 다르다", id)
		}
	}
}

// 볼륨 행을 지운 뒤 파일을 지우기 전에 죽은 상황.
func TestOrphanVolumeFileRemovedOnOpen(t *testing.T) {
	dir := t.TempDir()
	s, _, _ := Open(dir, Options{VolumeMax: 4096, WriteVolumes: 1})
	ids, _ := putMany(t, s, 8)
	for _, id := range ids[:4] {
		s.Delete(id)
	}
	s.Compact(0.3)
	s.Close()
	orphan := volumePath(dir, 1)
	if err := os.WriteFile(orphan, []byte("leftover"), 0o644); err != nil {
		t.Fatal(err)
	}
	s2 := openT(t, dir, Options{VolumeMax: 4096})
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("고아 볼륨 파일이 남았다: %v", err)
	}
	for _, id := range ids[4:] {
		if _, err := s2.Get(id); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDroppedGroupIsReclaimedEvenFromWriteVolume(t *testing.T) {
	s := openT(t, t.TempDir(), Options{})
	for i := 0; i < 5; i++ {
		s.Put(7, bytes.NewReader(randBytes(t, 10_000)), 10_000)
	}
	keep, data := randBytes(t, 3000), []byte(nil)
	info, _ := s.Put(8, bytes.NewReader(keep), 3000)
	data = keep
	if n, err := s.DropGroup(7); err != nil || n != 5 {
		t.Fatalf("%d %v", n, err)
	}
	before, _ := s.Stats()
	if before.SealedVolumes != 1 {
		t.Fatalf("지운 그룹이 있는 쓰기 볼륨을 봉인해야 한다 %+v", before)
	}
	if _, err := s.Compact(0.5); err != nil {
		t.Fatal(err)
	}
	after, _ := s.Stats()
	if after.Bytes >= before.Bytes/2 || after.DeletedBlobs != 0 {
		t.Fatalf("회수 안 됨 %+v → %+v", before, after)
	}
	if got := readAll(t, s, info.ID); !bytes.Equal(got, data) {
		t.Fatal("남은 그룹의 blob 이 상했다")
	}
}
