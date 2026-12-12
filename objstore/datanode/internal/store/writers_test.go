package store

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"sync"
	"testing"
	"time"
)

// 3-5: 쓰기 볼륨 N개 — 볼륨 고르기·봉인·재기동.

func TestDefaultWriteVolumesIsLogOfCores(t *testing.T) {
	for procs, want := range map[int]int{0: 1, 1: 1, 2: 2, 3: 2, 4: 2, 5: 3, 8: 3, 9: 4, 16: 4, 28: 5, 32: 5, 64: 6} {
		if got := defaultWriteVolumes(procs); got != want {
			t.Errorf("procs %d: %d, 기대 %d", procs, got, want)
		}
	}
}

func putN(t *testing.T, s *Store, n int) BlobInfo {
	t.Helper()
	info, err := s.Put(1, bytes.NewReader(randBytes(t, n)), int64(n))
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func volumeOf(t *testing.T, s *Store, id BlobID) uint32 {
	t.Helper()
	vol, _, _ := location(t, s, id)
	return vol
}

func sealed(t *testing.T, s *Store, vol uint32) bool {
	t.Helper()
	var v int
	if err := s.db.QueryRow(`SELECT sealed FROM volumes WHERE volume_id = ?`, vol).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v == 1
}

func sortedIDs(s *Store) []uint32 {
	ids := s.writeVolumeIDs()
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// 들어가는 볼륨 중 가장 찬 것(best fit), 큰 needle 은 들어가는 다른 볼륨으로, 어디에도 안 들어가면 거의 찬 볼륨을 봉인.
func TestVolumeChoiceBestFitAndSeal(t *testing.T) {
	s := openT(t, t.TempDir(), Options{VolumeMax: 10000, WriteVolumes: 2}) // 봉인 여유 = 10000/4 = 2500
	if s.opts.SealSlack != 2500 {
		t.Fatalf("봉인 여유 %d", s.opts.SealSlack)
	}
	a := putN(t, s, 8000) // 볼륨 1: 8048
	b := putN(t, s, 5000) // 1 에 안 들어감, 볼륨이 N개 미만 → 볼륨 2: 5048
	c := putN(t, s, 3000) // 2 에만 들어감 → 8096
	d := putN(t, s, 500)  // 둘 다 들어감 → 더 찬 2 → 8644
	e := putN(t, s, 1500) // 2 에 안 들어감 → 1(8048 → 9596). 거의 찬 볼륨을 작은 needle 로 채운다
	got := []uint32{volumeOf(t, s, a.ID), volumeOf(t, s, b.ID), volumeOf(t, s, c.ID), volumeOf(t, s, d.ID), volumeOf(t, s, e.ID)}
	if fmt.Sprint(got) != "[1 2 2 2 1]" {
		t.Fatalf("고른 볼륨 %v", got)
	}

	// 어디에도 안 들어가고 볼륨이 N개다 → 거의 찬 볼륨 중 가장 찬 1(남은 404) 을 봉인하고 새 볼륨 3
	f := putN(t, s, 4000)
	if v := volumeOf(t, s, f.ID); v != 3 || !sealed(t, s, 1) || sealed(t, s, 2) {
		t.Fatalf("볼륨 %d, 봉인 1:%v 2:%v", v, sealed(t, s, 1), sealed(t, s, 2))
	}
	// 볼륨 한도보다 큰 needle: 거의 찬 2(남은 1356)를 봉인하고 빈 볼륨 4 가 혼자 받는다. 다 찼으니 바로 봉인된다
	g := putN(t, s, 20000)
	if v := volumeOf(t, s, g.ID); v != 4 || !sealed(t, s, 2) || !sealed(t, s, 4) {
		t.Fatalf("큰 needle 볼륨 %d", v)
	}
	if ids := sortedIDs(s); fmt.Sprint(ids) != "[3]" {
		t.Fatalf("쓰기 볼륨 %v", ids)
	}
}

// 남은 공간이 넉넉한 볼륨뿐인데 needle 이 안 들어가면 가장 찬 쉬는 볼륨을 봉인한다(멈추지 않는다).
func TestVolumeChoiceSealsFullestWhenNothingNearFull(t *testing.T) {
	s := openT(t, t.TempDir(), Options{VolumeMax: 10000, WriteVolumes: 2, SealSlack: 100})
	putN(t, s, 5000) // 볼륨 1: 5048
	putN(t, s, 6000) // 볼륨 2: 6048
	h := putN(t, s, 6000)
	if v := volumeOf(t, s, h.ID); v != 3 || !sealed(t, s, 2) || sealed(t, s, 1) {
		t.Fatalf("볼륨 %d", v)
	}
}

// 어디에도 안 들어가는 needle 은 쓰는 중인 거의 찬 볼륨에 봉인 표시를 하고 기다린다. 그 쓰기가 끝나면 봉인되고
// 새 볼륨이 열린다. 표시된 볼륨은 다른 쓰기에 주지 않는다.
func TestBusyNearFullVolumeSealedOnRelease(t *testing.T) {
	s := openT(t, t.TempDir(), Options{VolumeMax: 10000, WriteVolumes: 2})
	must := func(v *writeVolume, err error) *writeVolume {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	a := must(s.acquireVolume(9000))
	s.releaseVolume(a, 9000)
	b := must(s.acquireVolume(5000))
	s.releaseVolume(b, 5000)
	a = must(s.acquireVolume(500))  // 둘 다 들어감 → 더 찬 1
	b = must(s.acquireVolume(4000)) // 2
	if a.id != 1 || b.id != 2 {
		t.Fatalf("a %d b %d", a.id, b.id)
	}
	got := make(chan *writeVolume)
	go func() { v, _ := s.acquireVolume(6000); got <- v }()
	select {
	case v := <-got:
		t.Fatalf("들어갈 곳이 없는데 볼륨 %d 를 받았다", v.id)
	case <-time.After(50 * time.Millisecond):
	}
	s.pool.mu.Lock()
	wanted := a.sealWanted
	s.pool.mu.Unlock()
	if !wanted {
		t.Fatal("쓰는 중인 거의 찬 볼륨에 봉인 표시가 없다")
	}
	s.releaseVolume(a, 9548)
	c := <-got
	if c.id != 3 || !sealed(t, s, 1) {
		t.Fatalf("c %d, 1 봉인 %v", c.id, sealed(t, s, 1))
	}
	s.releaseVolume(c, 0)
	s.releaseVolume(b, 9048)
}

// 같은 볼륨에 쓸 수 있으면(들어가는 볼륨이 쓰는 중) 볼륨을 N개보다 늘리지 않고 기다린다.
func TestWaitsForBusyFittingVolume(t *testing.T) {
	s := openT(t, t.TempDir(), Options{VolumeMax: 1 << 20, WriteVolumes: 1})
	v, _ := s.acquireVolume(100)
	got := make(chan *writeVolume)
	go func() { w, _ := s.acquireVolume(100); got <- w }()
	select {
	case <-got:
		t.Fatal("N=1 인데 두 번째 볼륨을 받았다")
	case <-time.After(50 * time.Millisecond):
	}
	s.releaseVolume(v, 0)
	if w := <-got; w.id != v.id {
		t.Fatalf("다른 볼륨 %d", w.id)
	}
	s.releaseVolume(v, 0)
}

// 동시 쓰기: 크기가 섞인 needle 을 16 고루틴이 쓴다. 쓰기 볼륨은 N개를 넘지 않고, 볼륨 경계를 넘는 needle 이 없으며
// (혼자 있는 큰 needle 제외), 볼륨마다 needle 이 빈틈·겹침 없이 이어진다. 재기동 뒤에도 모두 읽힌다.
func TestConcurrentWritesAcrossVolumes(t *testing.T) {
	dir := t.TempDir()
	const volMax = 64 << 10
	opts := Options{VolumeMax: volMax, WriteVolumes: 4, MemSpool: 16 << 10}
	s, _, err := Open(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	sizes := []int{0, 100, 1000, 5000, 20000, 40000, 70000} // 70000 > 볼륨 한도, 20000 은 파일 스풀
	var mu sync.Mutex
	want := map[BlobID][]byte{}
	maxOpen := 0
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				data := randBytes(t, sizes[(g+i)%len(sizes)])
				info, err := s.Put(uint32(g), bytes.NewReader(data), int64(len(data)))
				if err != nil {
					errs <- err
					return
				}
				open := len(s.writeVolumeIDs())
				mu.Lock()
				want[info.ID] = data
				maxOpen = max(maxOpen, open)
				mu.Unlock()
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if maxOpen > 4 {
		t.Fatalf("쓰기 볼륨이 %d 개까지 열렸다", maxOpen)
	}
	checkVolumeLayout(t, s, volMax)
	for id, data := range want {
		if got := readAll(t, s, id); !bytes.Equal(got, data) {
			t.Fatalf("%s: 내용이 다르다", id)
		}
	}
	s.Close()

	s2 := openT(t, dir, opts)
	for id, data := range want {
		if got := readAll(t, s2, id); !bytes.Equal(got, data) {
			t.Fatalf("%s: 재기동 후 내용이 다르다", id)
		}
	}
	if rep, _ := s2.Scrub(0); rep.NewCorrupt != 0 || rep.Checked != len(want) {
		t.Fatalf("스크럽 %+v", rep)
	}
}

// checkVolumeLayout 은 볼륨마다 needle 이 0 부터 빈틈 없이 이어지고 끝이 volumes.size·파일 크기와 같은지,
// 한도를 넘는 볼륨은 needle 하나뿐인지 본다(삭제가 없을 때).
func checkVolumeLayout(t *testing.T, s *Store, volMax int64) {
	t.Helper()
	rows, err := s.db.Query(`SELECT v.volume_id, v.size, b.offset, b.format, b.length FROM volumes v
		JOIN blobs b ON b.volume_id = v.volume_id ORDER BY v.volume_id, b.offset`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type vol struct {
		size, end int64
		count     int
	}
	vols := map[uint32]*vol{}
	for rows.Next() {
		var id uint32
		var size, off, length int64
		var format int
		rows.Scan(&id, &size, &off, &format, &length)
		v := vols[id]
		if v == nil {
			v = &vol{size: size}
			vols[id] = v
		}
		if off != v.end {
			t.Fatalf("볼륨 %d: needle 이 %d 에서 시작(기대 %d) — 겹침이나 빈틈", id, off, v.end)
		}
		v.end = off + needleSize(format, length)
		v.count++
	}
	for id, v := range vols {
		st, err := os.Stat(volumePath(s.dir, id))
		if err != nil || v.end != v.size || st.Size() != v.size {
			t.Fatalf("볼륨 %d: needle 끝 %d, 매핑 %d, 파일 %v (%v)", id, v.end, v.size, st, err)
		}
		if v.size > volMax && v.count != 1 {
			t.Fatalf("볼륨 %d 가 한도를 넘었다(%d, needle %d개)", id, v.size, v.count)
		}
	}
}

// 기동 시 봉인 안 된 볼륨이 여럿이면 각각 꼬리를 검사해 잘라 낸다. N 을 줄여 기동하면 덜 찬 것부터 봉인한다.
func TestReopenTruncatesEveryWriteVolume(t *testing.T) {
	dir := t.TempDir()
	opts := Options{VolumeMax: 10000, WriteVolumes: 3}
	s, _, _ := Open(dir, opts)
	want := map[BlobID][]byte{}
	for _, n := range []int{6000, 6000, 7000} { // 서로 안 들어가 볼륨 1·2·3
		data := randBytes(t, n)
		info, _ := s.Put(1, bytes.NewReader(data), int64(n))
		want[info.ID] = data
	}
	if ids := sortedIDs(s); fmt.Sprint(ids) != "[1 2 3]" {
		t.Fatalf("쓰기 볼륨 %v", ids)
	}
	s.Close()
	for vol, n := range map[uint32]int{1: 111, 3: 333} { // 이어 붙이고 커밋 전에 죽은 흔적
		f, _ := os.OpenFile(volumePath(dir, vol), os.O_WRONLY|os.O_APPEND, 0)
		f.Write(randBytes(t, n))
		f.Close()
	}

	s2, rep, err := Open(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	if rep.TruncatedBytes != 444 || rep.Truncated[1] != 111 || rep.Truncated[3] != 333 || rep.WriteVolumes != 3 {
		t.Fatalf("%+v", rep)
	}
	for id, data := range want {
		if got := readAll(t, s2, id); !bytes.Equal(got, data) {
			t.Fatal("꼬리 정리 후 내용이 다르다")
		}
	}
	more := putN(t, s2, 2500) // 셋 다 들어간다 → 가장 찬 3(7048 → 9596). 잘라 낸 끝 바로 뒤에 붙는다
	if v := volumeOf(t, s2, more.ID); v != 3 {
		t.Fatalf("볼륨 %d", v)
	}
	checkVolumeLayout(t, s2, 10000)
	s2.Close()

	s3, rep, err := Open(dir, Options{VolumeMax: 10000, WriteVolumes: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer s3.Close()
	// 남는 것은 가장 찬 볼륨 3(9596)
	if ids := sortedIDs(s3); fmt.Sprint(ids) != "[3]" || rep.WriteVolumes != 1 || !sealed(t, s3, 1) || !sealed(t, s3, 2) {
		t.Fatalf("N=1 로 재기동: 쓰기 볼륨 %v %+v", ids, rep)
	}
}

// 압축이 지운 볼륨 번호를 새 쓰기 볼륨이 다시 쓰지 않는다(그 번호의 옛 파일을 아직 읽는 요청이 있을 수 있다).
func TestVolumeIDsNeverReused(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, Options{VolumeMax: 10000, WriteVolumes: 2, SealSlack: 100})
	putN(t, s, 6000)         // 1
	gone := putN(t, s, 6000) // 2
	putN(t, s, 3000)         // 1 (같은 크기면 먼저 연 쪽)
	s.Delete(gone.ID)
	if err := s.sealVolumes([]uint32{2}); err != nil {
		t.Fatal(err)
	}
	s.bg.Wait() // 봉인 체크섬 계산이 볼륨 2 를 읽고 있으면 압축이 지우기를 미룬다
	reader, err := s.Get(mustFirstLive(t, s, 1)) // 볼륨 1 읽기는 상관없다
	if err != nil {
		t.Fatal(err)
	}
	reader.Close()
	if rep, err := s.Compact(0.5); err != nil || rep.Volumes != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	if _, err := os.Stat(volumePath(dir, 2)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("압축한 볼륨 2 가 남았다")
	}
	n := putN(t, s, 6000) // 1 에 안 들어감 → 새 볼륨. 볼륨 2 행은 없지만 번호는 3 이어야 한다
	if v := volumeOf(t, s, n.ID); v != 3 {
		t.Fatalf("새 볼륨 번호 %d", v)
	}
}

func mustFirstLive(t *testing.T, s *Store, vol uint32) BlobID {
	t.Helper()
	var raw string
	if err := s.db.QueryRow(`SELECT blob_id FROM blobs WHERE volume_id = ? AND deleted_at IS NULL LIMIT 1`, vol).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	id, _ := ParseBlobID(raw)
	return id
}

// 그룹을 버리면 그 사본이 든 쓰기 볼륨을 모두 봉인한다(쓰는 중이면 끝날 때). 다른 쓰기 볼륨은 그대로다.
func TestDropGroupSealsEveryWriteVolumeHoldingIt(t *testing.T) {
	s := openT(t, t.TempDir(), Options{VolumeMax: 10000, WriteVolumes: 3})
	for _, g := range []uint32{5, 5, 6} {
		if _, err := s.Put(g, bytes.NewReader(randBytes(t, 6000)), 6000); err != nil { // 볼륨 1·2·3
			t.Fatal(err)
		}
	}
	if n, err := s.DropGroup(5); err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	if !sealed(t, s, 1) || !sealed(t, s, 2) || sealed(t, s, 3) {
		t.Fatal("그룹 5 가 든 볼륨만 봉인돼야 한다")
	}
	if rep, _ := s.Compact(0.5); rep.Volumes != 2 {
		t.Fatalf("압축 %+v", rep)
	}
}

// 쓰기·압축·그룹 버리기·스크럽·닫기가 함께 돌아도(-race) 데이터 경합·교착이 없고, 닫힌 뒤 쓰기는 ErrClosed 다.
func TestWritersCompactionAndCloseTogether(t *testing.T) {
	dir := t.TempDir()
	s, _, _ := Open(dir, Options{VolumeMax: 32 << 10, WriteVolumes: 3})
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	stored := map[BlobID][]byte{}
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				data := randBytes(t, 500+(g*i*131)%9000)
				info, err := s.Put(uint32(g%3), bytes.NewReader(data), int64(len(data)))
				if errors.Is(err, ErrClosed) {
					return
				}
				if err != nil {
					t.Error(err)
					return
				}
				if i%3 == 0 {
					s.Delete(info.ID)
					continue
				}
				mu.Lock()
				stored[info.ID] = data
				mu.Unlock()
			}
		}(g)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := s.Compact(0.2); err != nil && !errors.Is(err, ErrClosed) {
				t.Error(err)
				return
			}
			if _, err := s.Scrub(0); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	time.Sleep(300 * time.Millisecond)
	if _, err := s.DropGroup(2); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	close(stop)
	wg.Wait()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(1, bytes.NewReader([]byte("x")), 1); !errors.Is(err, ErrClosed) {
		t.Fatalf("닫힌 뒤 쓰기: %v", err)
	}

	s2 := openT(t, dir, Options{VolumeMax: 32 << 10, WriteVolumes: 3})
	n := 0
	for id, data := range stored {
		b, err := s2.Get(id)
		if errors.Is(err, ErrNotFound) {
			continue // 그룹 2 를 버렸다
		}
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(b.Verified())
		b.Close()
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("%s: 재기동 후 내용이 다르다 %v", id, err)
		}
		n++
	}
	if n == 0 {
		t.Fatal("읽은 blob 이 없다")
	}
	t.Logf("blob %d 개 확인", n)
}

// 기다리는 쓰기는 온 순서로 볼륨을 받는다(새로 온 쓰기가 끼어들지 못한다). 먼저 온 쓰기에 안 들어가는 볼륨은
// 뒤의 쓰기가 먼저 가져가도 된다.
func TestWaitersServedInArrivalOrder(t *testing.T) {
	s := openT(t, t.TempDir(), Options{VolumeMax: 1 << 20, WriteVolumes: 1})
	held, _ := s.acquireVolume(100)
	queueLen := func() int {
		s.pool.mu.Lock()
		defer s.pool.mu.Unlock()
		return len(s.pool.queue)
	}
	order := make(chan int, 5)
	for i := 0; i < 5; i++ {
		go func() {
			v, err := s.acquireVolume(100)
			if err != nil {
				t.Error(err)
				return
			}
			order <- i
			s.releaseVolume(v, v.size)
		}()
		for queueLen() != i+1 { // 앞의 쓰기가 줄을 선 뒤에 다음 쓰기를 보낸다
			time.Sleep(time.Millisecond)
		}
	}
	s.releaseVolume(held, held.size)
	for want := 0; want < 5; want++ {
		if got := <-order; got != want {
			t.Fatalf("%d 번째로 %d 가 받았다", want, got)
		}
	}
}

func TestLaterSmallWriterMayTakeVolumeEarlierCannotUse(t *testing.T) {
	s := openT(t, t.TempDir(), Options{VolumeMax: 10000, WriteVolumes: 2, SealSlack: 100})
	a, _ := s.acquireVolume(9000)
	s.releaseVolume(a, 9000) // 볼륨 1: 남은 1000
	b, _ := s.acquireVolume(5000)
	if b.id != 2 {
		t.Fatalf("b %d", b.id)
	}
	// 4900 은 2(쓰는 중, 남은 5000)에만 들어가 줄을 선다. 그 뒤에 온 500 은 1(남은 1000)에 들어가는데,
	// 줄 앞의 4900 은 1 에 안 들어가므로 양보할 필요 없이 1 을 가져간다.
	got := make(chan uint32)
	go func() { v, _ := s.acquireVolume(4900); got <- v.id; s.releaseVolume(v, v.size) }()
	for {
		s.pool.mu.Lock()
		n := len(s.pool.queue)
		s.pool.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	small, err := s.acquireVolume(500)
	if err != nil || small.id != 1 {
		t.Fatalf("작은 쓰기 %v %v", small, err)
	}
	s.releaseVolume(small, 9548)
	s.releaseVolume(b, 5000)
	if id := <-got; id != 2 {
		t.Fatalf("줄 선 쓰기 %d", id)
	}
}
