package cluster

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/ecio"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/server"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/suspect"
)

// suspectSink 는 /suspect 로 받은 주소를 적는 배치 서비스다.
func suspectSink(t *testing.T) (*suspect.Reporter, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			URLs []string `json:"urls"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		got = append(got, body.URLs...)
		mu.Unlock()
		w.Write([]byte(`{"suspected":1}`))
	}))
	t.Cleanup(srv.Close)
	r := suspect.New("dn-target", srv.URL, "secret", slog.New(slog.DiscardHandler))
	return r, func() []string {
		r.Wait()
		mu.Lock()
		defer mu.Unlock()
		return append([]string{}, got...)
	}
}

// 재복제·옮기기의 출처에 닿지 못하면 배치 서비스에 알린다 — 확인되면 다음 하트비트의 지시가 다른 출처로 바뀐다.
func TestSyncReportsUnreachableSource(t *testing.T) {
	dead := httptest.NewServer(nil)
	dead.Close()
	reporter, reported := suspectSink(t)
	sy := NewSyncer(openStore(t), "secret", slog.New(slog.DiscardHandler))
	sy.SetSuspectReporter(reporter)
	if _, err := sy.pull(context.Background(), SyncInstruction{Group: 5, Source: dead.URL, Move: true}); err == nil {
		t.Fatal("닿지 않는 출처인데 성공")
	}
	if got := reported(); !slices.Equal(got, []string{dead.URL}) {
		t.Fatalf("보고 %v", got)
	}
}

// 재구성 중 닿지 못한 조각 노드도 알린다(재구성은 성공).
func TestRebuildReportsUnreachableMember(t *testing.T) {
	nodes := make([]ecNode, 6)
	for i := range nodes {
		nodes[i] = startECNode(t)
	}
	putEC(t, nodes, 9, "4+2", 1<<20+3, 5000)
	members := urlsOf(nodes)
	gone := members[2]
	nodes[2].srv.Close()
	reporter, reported := suspectSink(t)
	sy := NewSyncer(startECNode(t).store, "secret", slog.New(slog.DiscardHandler))
	sy.SetSuspectReporter(reporter)
	st, err := sy.pull(context.Background(), SyncInstruction{Group: 9, Source: members[0], Scheme: "ec",
		DataShards: 4, ParityShards: 2, Shard: 5, Members: members})
	if err != nil || st.rebuilt != 2 {
		t.Fatalf("%+v %v", st, err)
	}
	if got := reported(); !slices.Equal(got, []string{gone}) {
		t.Fatalf("보고 %v(닿지 못한 구성원 하나를 한 번)", got)
	}
}

// 옮기던 옛 노드의 본문이 멈추면(본문 도중에 죽은 노드) 그 노드를 알린다.
func TestStalledOldMemberIsReported(t *testing.T) {
	nodes := make([]ecNode, 6)
	for i := range nodes {
		nodes[i] = startECNode(t)
	}
	putEC(t, nodes, 9, "4+2", 2<<20)
	const position = 3
	h := server.New(nodes[position].store, "secret", slog.New(slog.DiscardHandler))
	release := make(chan struct{})
	stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(ecio.RawHeader) != "" {
			h.ServeHTTP(&stallWriter{ResponseWriter: w, left: 4096, release: release}, r)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { close(release); stalled.Close() })
	members := urlsOf(nodes)
	members[position] = stalled.URL
	reporter, reported := suspectSink(t)
	sy := NewSyncer(startECNode(t).store, "secret", slog.New(slog.DiscardHandler))
	sy.SetSuspectReporter(reporter)
	sy.stallTimeout = 200 * time.Millisecond
	if _, err := sy.pull(context.Background(), SyncInstruction{Group: 9, Source: nodes[0].srv.URL, Scheme: "ec",
		DataShards: 4, ParityShards: 2, Shard: position, Members: members, Move: true}); err != nil {
		t.Fatal(err)
	}
	if got := reported(); !slices.Equal(got, []string{stalled.URL}) {
		t.Fatalf("보고 %v", got)
	}
}
