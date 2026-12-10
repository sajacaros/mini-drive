package suspect

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// fakePlacement 는 받은 /suspect 보고를 적는 배치 서비스다.
type fakePlacement struct {
	mu      sync.Mutex
	reports []map[string]any
	srv     *httptest.Server
}

func newFakePlacement(t *testing.T) *fakePlacement {
	p := &fakePlacement{}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/suspect" || r.Header.Get("X-Objstore-Token") != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		p.mu.Lock()
		p.reports = append(p.reports, body)
		p.mu.Unlock()
		w.Write([]byte(`{"suspected":1}`))
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *fakePlacement) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.reports)
}

func TestReportCarriesReporterAndIsRateLimitedPerTarget(t *testing.T) {
	p := newFakePlacement(t)
	r := New("dn7", p.srv.URL, "secret", slog.New(slog.DiscardHandler))
	now := time.Unix(1_000_000, 0)
	r.now = func() time.Time { return now }

	for i := 0; i < 10; i++ {
		r.Report("http://dn3/", "조각 읽기")
	}
	r.Report("http://dn4", "조각 읽기")
	r.Wait()
	if c := p.count(); c != 2 {
		t.Fatalf("보고 %d 건(대상 둘, 대상마다 한 번이어야 한다)", c)
	}
	first := p.reports[0]
	if first["reporter"] != "dn7" {
		t.Fatalf("보고자 id 가 없다 %v", first)
	}
	now = now.Add(4 * time.Second)
	r.Report("http://dn3", "조각 읽기")
	r.Wait()
	if c := p.count(); c != 2 {
		t.Fatalf("5초 안에 같은 대상을 다시 보냈다(%d)", c)
	}
	now = now.Add(2 * time.Second)
	r.Report("http://dn3", "조각 읽기")
	r.Wait()
	if c := p.count(); c != 3 {
		t.Fatalf("5초 뒤에는 다시 보내야 한다(%d)", c)
	}
}

func TestReportDoesNotBlockWhenPlacementIsDown(t *testing.T) {
	// 연결은 받지만 답하지 않는 배치 서비스 — Report 는 기다리지 않는다
	hang := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-hang }))
	defer srv.Close()
	defer close(hang)
	r := New("dn1", srv.URL, "secret", slog.New(slog.DiscardHandler))
	started := time.Now()
	r.Report("http://dn2", "조각 읽기")
	if d := time.Since(started); d > 50*time.Millisecond {
		t.Fatalf("보고가 부른 쪽을 %v 붙잡았다", d)
	}

	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	r2 := New("dn1", url, "secret", slog.New(slog.DiscardHandler))
	r2.Report("http://dn2", "조각 읽기")
	r2.Wait() // 실패는 로그만 — 패닉·오류 없이 끝난다
}

func TestNilReporterIsNoop(t *testing.T) {
	var r *Reporter
	r.Report("http://dn2", "x")
	r.Wait()
}
