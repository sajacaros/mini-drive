package store

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestMeasureWriteVolumes 는 쓰기 볼륨 1개 대 N개의 동시 쓰기 처리량·p99 지연을 잰다(spec 3.2절 측정 표).
// 평소에는 건너뛴다. tmpfs(/tmp)에서는 fsync 가 아무 일도 하지 않으므로 실제 디스크 위의 디렉터리를 준다.
//
//	DATANODE_MEASURE_DIR=$HOME/.cache/objstore-measure go test -run TestMeasureWriteVolumes -v -timeout 30m ./internal/store
//	DATANODE_MEASURE_VOLUMES=1,4 (기본 1 과 기본 N) DATANODE_MEASURE_MB=320 (칸마다 쓰는 양)
func TestMeasureWriteVolumes(t *testing.T) {
	root := os.Getenv("DATANODE_MEASURE_DIR")
	if root == "" {
		t.Skip("DATANODE_MEASURE_DIR 가 없다")
	}
	volumes := []int{1, Options{}.withDefaults().WriteVolumes}
	if v := os.Getenv("DATANODE_MEASURE_VOLUMES"); v != "" {
		volumes = nil
		for _, f := range bytes.Split([]byte(v), []byte(",")) {
			n, _ := strconv.Atoi(string(f))
			volumes = append(volumes, n)
		}
	}
	perCellMB := 320
	if v := os.Getenv("DATANODE_MEASURE_MB"); v != "" {
		perCellMB, _ = strconv.Atoi(v)
	}
	repeat := 3
	if v := os.Getenv("DATANODE_MEASURE_REPEAT"); v != "" {
		repeat, _ = strconv.Atoi(v)
	}
	// 호스트 쪽 플러시가 가끔 수백 ms 멈춰 한 번 잰 값은 흔들린다. 같은 칸을 repeat 번(볼륨 수를 번갈아) 재서 중앙값을 적는다.
	t.Logf("| 크기 | 동시 쓰기 | 볼륨 | 쓰기 수×%d | MB/s 중앙값 (최소~최대) | p50 ms | p99 ms | 쓰인 볼륨 |", repeat)
	t.Logf("|---|---|---|---|---|---|---|---|")
	for _, size := range []int{200 << 10, 8 << 20} {
		count := max(perCellMB<<20/size, 64)
		for _, conc := range []int{1, 4, 16} {
			runs := make([][]cellResult, len(volumes))
			for r := 0; r < repeat; r++ {
				for i, vols := range volumes {
					dir, err := os.MkdirTemp(root, "m-")
					if err != nil {
						t.Fatal(err)
					}
					runs[i] = append(runs[i], measureCell(t, dir, vols, conc, size, count))
					os.RemoveAll(dir)
				}
			}
			for i, vols := range volumes {
				rs := runs[i]
				med := func(f func(cellResult) float64) (float64, float64, float64) {
					v := make([]float64, len(rs))
					for j, r := range rs {
						v[j] = f(r)
					}
					sort.Float64s(v)
					return v[len(v)/2], v[0], v[len(v)-1]
				}
				mbps, lo, hi := med(func(r cellResult) float64 { return r.mbps })
				p50, _, _ := med(func(r cellResult) float64 { return r.p50 })
				p99, _, _ := med(func(r cellResult) float64 { return r.p99 })
				t.Logf("| %s | %d | %d | %d | %.0f (%.0f~%.0f) | %.1f | %.1f | %d |", human(size), conc, vols, count,
					mbps, lo, hi, p50, p99, rs[0].used)
			}
		}
	}
}

func (o Options) withDefaults() Options { o.fill(); return o }

func human(n int) string {
	if n >= 1<<20 {
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return fmt.Sprintf("%d KiB", n>>10)
}

type cellResult struct {
	mbps, p50, p99 float64
	used           int
}

func measureCell(t *testing.T, dir string, vols, conc, size, count int) cellResult {
	s, _, err := Open(filepath.Clean(dir), Options{WriteVolumes: vols})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	payload := randBytes(t, size)
	lat := make([]time.Duration, count)
	var next atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	for g := 0; g < conc; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= count {
					return
				}
				t0 := time.Now()
				if _, err := s.Put(1, bytes.NewReader(payload), int64(size)); err != nil {
					t.Error(err)
					return
				}
				lat[i] = time.Since(t0)
			}
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	pct := func(p float64) float64 {
		return float64(lat[min(len(lat)-1, int(p*float64(len(lat))))].Microseconds()) / 1000
	}
	var used int
	s.db.QueryRow(`SELECT COUNT(DISTINCT volume_id) FROM blobs`).Scan(&used)
	return cellResult{
		mbps: float64(size) * float64(count) / (1 << 20) / elapsed.Seconds(),
		p50:  pct(0.50), p99: pct(0.99), used: used,
	}
}
