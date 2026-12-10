package placement

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeProbe 는 주소별로 닿는지 정해 두는 탐침이다. gate 가 있으면 닫힐 때까지 탐침을 붙잡는다(합치기 확인용).
type fakeProbe struct {
	mu    sync.Mutex
	down  map[string]bool
	calls atomic.Int32
	gate  chan struct{}
}

func (p *fakeProbe) probe(ctx context.Context, url string) error {
	p.calls.Add(1)
	if p.gate != nil {
		<-p.gate
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down[url] {
		return errors.New("닿지 않음")
	}
	return nil
}

func suspectCluster(t *testing.T, cfg Config) (*Service, *fakeClock, *fakeProbe) {
	t.Helper()
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	p := &fakeProbe{down: map[string]bool{}}
	cfg.Probe = p.probe
	if cfg.DesiredGroups == 0 {
		cfg.DesiredGroups = 1
	}
	s := open(t, t.TempDir(), clock, cfg)
	for _, n := range [][2]string{{"dn1", "a"}, {"dn2", "b"}, {"dn3", "c"}} {
		beat(t, s, n[0], n[1], nil)
	}
	clock.advance(time.Second)
	return s, clock, p
}

func memberSuspect(s *Service, id string) bool {
	for _, g := range s.Map().Groups {
		for _, m := range g.Members {
			if m.NodeID == id {
				return m.Suspect
			}
		}
	}
	return false
}

func TestReportMarksOnlyWhenProbeAlsoFails(t *testing.T) {
	s, _, p := suspectCluster(t, Config{})
	// 보고자 쪽만 끊겼다 — 배치 서비스는 닿는다
	if got := s.Report("dn1", []string{"http://dn2"}); got != 0 {
		t.Fatalf("닿는 노드를 의심했다: %d", got)
	}
	if memberSuspect(s, "dn2") {
		t.Fatal("맵에 의심이 실렸다")
	}
	if _, err := s.Assign(0); err != nil {
		t.Fatalf("멀쩡한 노드 보고로 쓰기를 막았다: %v", err)
	}
	// 정말 닿지 않는다
	p.down["http://dn2"] = true
	if got := s.Report("dn1", []string{"http://dn2/", "http://unknown"}); got != 1 {
		t.Fatalf("의심 수 %d", got)
	}
	if !memberSuspect(s, "dn2") {
		t.Fatal("맵에 의심이 없다")
	}
	if _, err := s.Assign(0); !errors.Is(err, ErrNoWritableGroup) {
		t.Fatalf("의심받는 노드가 든 그룹에 배정했다: %v", err)
	}
	// 이미 의심 중이면 다시 찌르지 않는다
	before := p.calls.Load()
	if s.Report("api", []string{"http://dn2"}) != 1 || p.calls.Load() != before {
		t.Fatal("이미 의심인 노드를 다시 찔렀다")
	}
}

func TestReportProbesAreCoalescedPerNode(t *testing.T) {
	s, _, p := suspectCluster(t, Config{})
	p.down["http://dn3"] = true
	p.gate = make(chan struct{})
	var wg sync.WaitGroup
	results := make([]int, 8)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = s.Report("dn"+string(rune('a'+i)), []string{"http://dn3"})
		}()
	}
	// 모두 들어와 기다릴 때까지
	deadline := time.Now().Add(2 * time.Second)
	for p.calls.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	close(p.gate)
	wg.Wait()
	if c := p.calls.Load(); c != 1 {
		t.Fatalf("같은 노드에 탐침 %d 번", c)
	}
	for i, r := range results {
		if r != 1 {
			t.Fatalf("보고 %d 의 결과 %d", i, r)
		}
	}
}

func TestHeartbeatClearsConfirmedSuspicion(t *testing.T) {
	s, clock, p := suspectCluster(t, Config{})
	p.down["http://dn2"] = true
	s.Report("api", []string{"http://dn2"})
	if !memberSuspect(s, "dn2") {
		t.Fatal("의심이 없다")
	}
	clock.advance(time.Second)
	beat(t, s, "dn2", "b", map[uint32]int{1: 5})
	if memberSuspect(s, "dn2") {
		t.Fatal("하트비트가 의심을 지우지 않았다")
	}
	if _, err := s.Assign(0); err != nil {
		t.Fatalf("하트비트 뒤에도 배정하지 않는다: %v", err)
	}
}

func TestProbeRacingHeartbeatDoesNotSuspect(t *testing.T) {
	s, clock, p := suspectCluster(t, Config{})
	p.down["http://dn2"] = true
	p.gate = make(chan struct{})
	done := make(chan int)
	go func() { done <- s.Report("api", []string{"http://dn2"}) }()
	for p.calls.Load() < 1 {
		time.Sleep(time.Millisecond)
	}
	clock.advance(time.Second)
	beat(t, s, "dn2", "b", map[uint32]int{1: 5}) // 탐침 도중 하트비트 — 살아 있다
	close(p.gate)
	if got := <-done; got != 0 || memberSuspect(s, "dn2") {
		t.Fatalf("탐침 도중 하트비트가 온 노드를 의심했다: %d", got)
	}
}

// 의심은 대체(재복제)를 부르지 않는다 — 대체는 하트비트가 ReplaceAfter 넘게 없을 때만이다.
func TestSuspicionNeverTriggersReplacement(t *testing.T) {
	s, clock, p := suspectCluster(t, Config{ReplaceAfter: time.Minute})
	beat(t, s, "dn4", "d", nil) // 대체 후보
	p.down["http://dn3"] = true
	// dn3 은 하트비트를 계속 보내면서(배치 서비스와는 이어져 있음) 데이터 경로에서 의심을 거듭 받는다
	for i := 0; i < 10; i++ {
		clock.advance(30 * time.Second)
		for _, n := range [][2]string{{"dn1", "a"}, {"dn2", "b"}, {"dn3", "c"}, {"dn4", "d"}} {
			beat(t, s, n[0], n[1], map[uint32]int{1: 5})
		}
		clock.advance(time.Second)
		s.Report("dn1", []string{"http://dn3"})
		if err := s.Reconcile(); err != nil {
			t.Fatal(err)
		}
		if st := memberStates(s, 1); st["dn3"] != InSync || st["dn4"] != "" {
			t.Fatalf("의심만으로 대체했다 %v", st)
		}
	}
	// 의심 중인 노드가 하트비트를 멈추면 그때부터 ReplaceAfter 를 센다 — 의심 시각이 아니라
	clock.advance(50 * time.Second)
	for _, n := range [][2]string{{"dn1", "a"}, {"dn2", "b"}, {"dn4", "d"}} {
		beat(t, s, n[0], n[1], map[uint32]int{1: 5})
	}
	if st := memberStates(s, 1); st["dn3"] != InSync {
		t.Fatalf("마지막 하트비트 뒤 1분이 안 됐는데 대체했다 %v", st)
	}
	clock.advance(15 * time.Second)
	for _, n := range [][2]string{{"dn1", "a"}, {"dn2", "b"}, {"dn4", "d"}} {
		beat(t, s, n[0], n[1], map[uint32]int{1: 5})
	}
	if st := memberStates(s, 1); st["dn4"] != Syncing {
		t.Fatalf("하트비트가 끊긴 지 1분이 넘었는데 대체하지 않았다 %v", st)
	}
}

func TestHTTPSuspectProbesAndLogsReporter(t *testing.T) {
	s, _, p := suspectCluster(t, Config{})
	p.down["http://dn1"] = true
	ts := httptest.NewServer(Handler(s, "secret", slog.New(slog.DiscardHandler)))
	defer ts.Close()
	post := func(body any) int {
		var buf bytes.Buffer
		json.NewEncoder(&buf).Encode(body)
		req, _ := http.NewRequest("POST", ts.URL+"/suspect", &buf)
		req.Header.Set(TokenHeader, "secret")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out struct {
			Suspected int `json:"suspected"`
		}
		json.NewDecoder(res.Body).Decode(&out)
		return out.Suspected
	}
	if got := post(map[string]any{"urls": []string{"http://dn1", "http://dn2"}, "reporter": "dn3"}); got != 1 {
		t.Fatalf("의심 수 %d", got)
	}
	if !memberSuspect(s, "dn1") || memberSuspect(s, "dn2") {
		t.Fatal("닿지 않는 노드만 의심해야 한다")
	}
}

func TestHealthProbe(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ok.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := healthProbe(ctx, ok.URL+"/"); err != nil {
		t.Fatalf("닿는 노드: %v", err)
	}
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	if err := healthProbe(ctx, url); err == nil {
		t.Fatal("닫힌 노드가 닿는다고 한다")
	}
}

// 주·부 노드 사이만 끊긴 쓰기 실패: 탐침은 성공해 노드는 의심받지 않지만, 그룹은 쉼 동안 쓰기 배정에서 빠지고
// 쓰기는 다른 그룹으로 간다. 쉼이 끝나면 돌아온다.
func TestWriteFailureCoolsGroupEvenWhenProbeSucceeds(t *testing.T) {
	s, clock, _ := suspectCluster(t, Config{DesiredGroups: 2, WriteCooldown: 5 * time.Second})
	beat(t, s, "dn4", "d", nil) // 그룹 2 를 위해 노드를 더
	for _, n := range [][2]string{{"dn1", "a"}, {"dn2", "b"}, {"dn3", "c"}} {
		beat(t, s, n[0], n[1], nil)
	}
	if len(s.Map().Groups) != 2 {
		t.Fatalf("그룹 %d개", len(s.Map().Groups))
	}
	if !s.CoolGroup(1, "api") || s.CoolGroup(99, "api") {
		t.Fatal("알려진 그룹만 쉬게 한다")
	}
	if s.Report("api", []string{"http://dn2"}) != 0 || memberSuspect(s, "dn2") {
		t.Fatal("탐침이 성공했는데 노드를 의심했다")
	}
	for i := 0; i < 6; i++ {
		a, err := s.Assign(0)
		if err != nil || a.Group == 1 {
			t.Fatalf("쉬는 그룹에 배정했다 %+v %v", a, err)
		}
	}
	if s.Map().Groups[0].Writable {
		t.Fatal("맵에 쓰기 가능으로 보인다")
	}
	clock.advance(5 * time.Second)
	seen := map[uint32]bool{}
	for i := 0; i < 4; i++ {
		a, _ := s.Assign(0)
		seen[a.Group] = true
	}
	if !seen[1] {
		t.Fatal("쉼이 끝났는데 돌아오지 않았다")
	}
	// 또 실패하면 다시 쉰다
	s.CoolGroup(1, "api")
	if a, _ := s.Assign(0); a.Group == 1 {
		t.Fatal("다시 건 쉼이 듣지 않는다")
	}
}

// 읽기 경로의 보고(그룹 없음)는 그룹을 쉬게 하지 않는다. HTTP 본문의 group 만 쉼을 건다.
func TestHTTPSuspectGroupCoolsOnlyWithGroup(t *testing.T) {
	s, _, _ := suspectCluster(t, Config{})
	ts := httptest.NewServer(Handler(s, "secret", slog.New(slog.DiscardHandler)))
	defer ts.Close()
	post := func(body string) map[string]any {
		req, _ := http.NewRequest("POST", ts.URL+"/suspect", bytes.NewBufferString(body))
		req.Header.Set(TokenHeader, "secret")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		json.NewDecoder(res.Body).Decode(&out)
		return out
	}
	post(`{"urls":["http://dn2"],"reporter":"dn5"}`)
	if _, err := s.Assign(0); err != nil {
		t.Fatalf("읽기 보고가 그룹을 쉬게 했다: %v", err)
	}
	if out := post(`{"urls":["http://dn2"],"reporter":"api","group":1}`); out["cooled"] != true || out["suspected"] != float64(0) {
		t.Fatalf("%v", out)
	}
	if _, err := s.Assign(0); !errors.Is(err, ErrNoWritableGroup) {
		t.Fatalf("쓰기 실패 보고 뒤에도 그룹 1 에 배정했다: %v", err)
	}
	if memberSuspect(s, "dn2") {
		t.Fatal("탐침이 성공했는데 의심했다")
	}
}
