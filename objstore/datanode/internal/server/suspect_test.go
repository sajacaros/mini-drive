package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/suspect"
)

// recordingPlacement 는 /suspect 로 받은 주소를 적는다.
type recordingPlacement struct {
	mu   sync.Mutex
	urls []string
	who  []string
}

func (p *recordingPlacement) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			URLs     []string `json:"urls"`
			Reporter string   `json:"reporter"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		p.mu.Lock()
		p.urls = append(p.urls, body.URLs...)
		p.who = append(p.who, body.Reporter)
		p.mu.Unlock()
		w.Write([]byte(`{"suspected":1}`))
	})
}

func (p *recordingPlacement) reported() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string{}, p.urls...)
}

func startReportingNode(t *testing.T, r *suspect.Reporter) node {
	t.Helper()
	st, _, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(st, "secret", slog.New(slog.DiscardHandler), WithSuspectReporter(r)))
	t.Cleanup(func() { srv.Close(); st.Close() })
	return node{srv: srv, store: st}
}

func ecGetHeader(t *testing.T, via node, all []node, id string) ([]byte, int, http.Header) {
	t.Helper()
	req, _ := http.NewRequest("GET", via.srv.URL+"/blobs/"+id, nil)
	req.Header.Set(TokenHeader, "secret")
	req.Header.Set(ShardsHeader, shardsHeader(all))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return body, res.StatusCode, res.Header
}

// 코디네이터는 조각 노드에 닿지 못하면 복원해 200 을 주면서도 그 노드를 배치 서비스에 알리고 응답 헤더에 싣는다.
// 같은 대상은 5초에 한 번만 알린다.
func TestCoordinatorReportsUnreachableShardEvenWhenReconstructionSucceeds(t *testing.T) {
	p := &recordingPlacement{}
	ps := httptest.NewServer(p.handler())
	defer ps.Close()
	reporter := suspect.New("dn-coord", ps.URL, "secret", slog.New(slog.DiscardHandler))
	nodes := startNodes(t, 6)
	nodes[5] = startReportingNode(t, reporter) // 코디네이터(패리티 조각 1)
	data := payload(1<<20 + 5)
	res := do(t, "PUT", nodes[0].srv.URL+"/blobs?group=9", data, map[string]string{ShardsHeader: shardsHeader(nodes)})
	var pr putResponse
	json.NewDecoder(res.Body).Decode(&pr)

	dead := nodes[1].srv.URL
	nodes[1].srv.Close() // 데이터 조각 1
	for i := 0; i < 5; i++ {
		got, status, h := ecGetHeader(t, nodes[5], nodes, pr.BlobID)
		if status != 200 || !bytes.Equal(got, data) {
			t.Fatalf("복원 읽기 %d", status)
		}
		if h.Get(UnreachableHeader) != dead {
			t.Fatalf("응답 헤더 %q", h.Get(UnreachableHeader))
		}
	}
	reporter.Wait()
	if got := p.reported(); len(got) != 1 || got[0] != dead || p.who[0] != "dn-coord" {
		t.Fatalf("보고 %v %v(닿지 못한 조각 노드 하나를 한 번만)", got, p.who)
	}

	// 503(복원 불가)이어도 닿지 못한 노드는 알린다 — 다른 노드들이다
	nodes[2].srv.Close()
	nodes[3].srv.Close()
	if _, status, h := ecGetHeader(t, nodes[5], nodes, pr.BlobID); status != http.StatusServiceUnavailable ||
		!strings.Contains(h.Get(UnreachableHeader), nodes[2].srv.URL) {
		t.Fatalf("%d %q", status, h.Get(UnreachableHeader))
	}
	reporter.Wait()
	if got := p.reported(); len(got) != 3 {
		t.Fatalf("보고 %v", got)
	}
}

// 배치 서비스가 죽어 있어도(답하지 않아도) 코디네이터의 읽기는 정상이고 늦어지지 않는다.
func TestCoordinatorReadUnaffectedByDeadPlacement(t *testing.T) {
	hang := make(chan struct{})
	ps := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-hang }))
	defer ps.Close()
	defer close(hang)
	reporter := suspect.New("dn-coord", ps.URL, "secret", slog.New(slog.DiscardHandler))
	nodes := startNodes(t, 6)
	nodes[4] = startReportingNode(t, reporter)
	data := payload(300_001)
	res := do(t, "PUT", nodes[0].srv.URL+"/blobs?group=9", data, map[string]string{ShardsHeader: shardsHeader(nodes)})
	var pr putResponse
	json.NewDecoder(res.Body).Decode(&pr)
	nodes[0].srv.Close()
	started := time.Now()
	got, status, _ := ecGetHeader(t, nodes[4], nodes, pr.BlobID)
	if status != 200 || !bytes.Equal(got, data) {
		t.Fatalf("읽기 %d", status)
	}
	if d := time.Since(started); d > time.Second {
		t.Fatalf("배치 서비스가 답하지 않는 동안 읽기가 %v 걸렸다", d)
	}
}

// 노드가 HTTP 로 실패를 답한 것(살아 있다)은 알리지 않는다 — 여기서는 조각 없이 404 를 주는 노드.
func TestCoordinatorDoesNotReportNodeThatAnswers(t *testing.T) {
	p := &recordingPlacement{}
	ps := httptest.NewServer(p.handler())
	defer ps.Close()
	reporter := suspect.New("dn-coord", ps.URL, "secret", slog.New(slog.DiscardHandler))
	nodes := startNodes(t, 6)
	nodes[5] = startReportingNode(t, reporter)
	data := payload(200_003)
	res := do(t, "PUT", nodes[0].srv.URL+"/blobs?group=9", data, map[string]string{ShardsHeader: shardsHeader(nodes)})
	var pr putResponse
	json.NewDecoder(res.Body).Decode(&pr)
	if err := nodes[2].store.Delete(mustID(t, pr.BlobID)); err != nil {
		t.Fatal(err)
	}
	got, status, h := ecGetHeader(t, nodes[5], nodes, pr.BlobID)
	if status != 200 || !bytes.Equal(got, data) || h.Get(UnreachableHeader) != "" {
		t.Fatalf("%d %q", status, h.Get(UnreachableHeader))
	}
	reporter.Wait()
	if got := p.reported(); len(got) != 0 {
		t.Fatalf("살아 있는 노드를 알렸다 %v", got)
	}
}

// refusingTransport 는 dead 주소로 가는 연결을 바로 거절하고(멈춘 노드) 그 횟수를 센다.
type refusingTransport struct {
	mu    sync.Mutex
	dead  map[string]bool
	dials map[string]int
}

func (t *refusingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	base := "http://" + r.URL.Host
	t.mu.Lock()
	dead := t.dead[base]
	if dead {
		t.dials[base]++
	}
	t.mu.Unlock()
	if dead {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("연결 거절(멈춘 노드 흉내)")}
	}
	return http.DefaultTransport.RoundTrip(r)
}

// 한 요청 안에서 닿지 못한 조각 노드는 다음 조각을 읽을 때 다시 시도하지 않는다(힌트로 넘긴다).
// E2E 에서 찾음: 8+4 에서 조각 넷(0~3)을 잃자 첫 요청이 42초 — 조각마다 같은 죽은 노드들에 연결 제한 2초씩.
func TestCoordinatorRemembersUnreachableShardsWithinOneRequest(t *testing.T) {
	nodes := startNodes(t, 12)
	data := payload(8<<20 + 5)
	res := do(t, "PUT", nodes[0].srv.URL+"/blobs?group=11", data,
		map[string]string{ShardsHeader: shardsHeader(nodes), CodeHeader: "8+4"})
	var pr putResponse
	json.NewDecoder(res.Body).Decode(&pr)

	rt := &refusingTransport{dead: map[string]bool{}, dials: map[string]int{}}
	for _, n := range nodes[:4] {
		rt.dead[n.srv.URL] = true
	}
	// 코디네이터 = 조각 11 의 주인. 같은 저장소를 쓰는 두 번째 핸들러로 전송만 바꾼다
	coord := httptest.NewServer(New(nodes[11].store, "secret", slog.New(slog.DiscardHandler),
		func(s *Server) { s.ec.client = &http.Client{Transport: rt} }))
	defer coord.Close()
	via := node{srv: coord, store: nodes[11].store}
	all := append([]node{}, nodes...)
	all[11] = via
	got, status := ecGetCode(t, via, all, "8+4", pr.BlobID, "")
	if status != 200 || !bytes.Equal(got, data) {
		t.Fatalf("복원 읽기 %d", status)
	}
	for _, n := range nodes[:4] {
		if c := rt.dials[n.srv.URL]; c != 1 {
			t.Fatalf("%s 에 %d 번 연결을 시도했다(한 번이어야 한다) %v", n.srv.URL, c, rt.dials)
		}
	}
}
