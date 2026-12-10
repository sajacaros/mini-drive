package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
)

// fakeCluster 는 GET /cluster 로 그룹 하나만 알려 주는 배치 서비스다.
func fakeCluster(t *testing.T, g mapGroup) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cluster" || r.Header.Get("X-Objstore-Token") != "secret" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"groups": []mapGroup{g}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func groupOf(id uint32, scheme string, k, m int, nodes []ecNode) mapGroup {
	g := mapGroup{ID: id, Scheme: scheme, DataShards: k, ParityShards: m}
	for i, n := range nodes {
		g.Members = append(g.Members, mapMember{NodeID: "dn" + string(rune('a'+i)), URL: n.srv.URL, State: "in_sync", Up: true})
	}
	return g
}

// flip 은 blob 데이터의 at 번째 바이트를 뒤집는다.
func flip(t *testing.T, st *store.Store, id store.BlobID, at int64) {
	t.Helper()
	path, start, err := st.Locate(id)
	if err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(path, os.O_RDWR, 0)
	defer f.Close()
	b := make([]byte, 1)
	f.ReadAt(b, start+at)
	b[0] ^= 0xff
	f.WriteAt(b, start+at)
}

// markByRead 는 읽기 검증으로 손상을 드러낸다(손상 표시가 적힌다).
func markByRead(t *testing.T, st *store.Store, id store.BlobID) {
	t.Helper()
	b, err := st.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err := b.ReadVerified(0, b.Size); err == nil {
		t.Fatal("손상을 못 잡았다")
	}
}

// 복제 그룹: 손상된 사본은 다른 구성원에서 받아 고친다. 첫 출처도 손상이면 다음 출처로 넘어간다.
func TestHealerRepairsReplicaFromHealthyMember(t *testing.T) {
	nodes := []ecNode{startECNode(t), startECNode(t), startECNode(t)}
	data := make([]byte, 300<<10)
	for i := range data {
		data[i] = byte(i * 7)
	}
	res := ecRequest(t, "PUT", nodes[0].srv.URL+"/blobs?group=3", data, nil)
	res.Body.Close()
	ids, _ := nodes[0].store.List(3, "", farFuture(), 10)
	id := ids[0].ID
	for _, n := range nodes[1:] {
		if _, err := n.store.PutWithID(3, id, bytes.NewReader(data), int64(len(data)), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	flip(t, nodes[0].store, id, 1000)
	flip(t, nodes[1].store, id, 2000) // 첫 출처도 손상 — 출처가 검증 후 "손상"으로 답한다
	markByRead(t, nodes[0].store, id)

	h := NewHealer(nodes[0].store, NewSyncer(nodes[0].store, "secret", slog.New(slog.DiscardHandler)),
		fakeCluster(t, groupOf(3, "replica", 0, 0, nodes)), "secret", nodes[0].srv.URL, slog.New(slog.DiscardHandler))
	rep, err := h.HealOnce(context.Background())
	if err != nil || rep.Healed != 1 || rep.Failed != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
	if got := read(t, nodes[0].store, id); !bytes.Equal(got, data) {
		t.Fatal("고친 사본이 원본과 다르다")
	}
	// 다음 차례: 노드 1 의 손상(출처로 쓰일 때 드러나 표시됐다)도 고친다
	h1 := NewHealer(nodes[1].store, NewSyncer(nodes[1].store, "secret", slog.New(slog.DiscardHandler)),
		fakeCluster(t, groupOf(3, "replica", 0, 0, nodes)), "secret", nodes[1].srv.URL, slog.New(slog.DiscardHandler))
	if rep, err := h1.HealOnce(context.Background()); err != nil || rep.Healed != 1 {
		t.Fatalf("출처 쪽 손상 %+v %v", rep, err)
	}
	if got := read(t, nodes[1].store, id); !bytes.Equal(got, data) {
		t.Fatal("노드 1 사본이 원본과 다르다")
	}
	if rep, _ := h.HealOnce(context.Background()); rep != (HealReport{}) {
		t.Fatalf("고칠 것이 남았다 %+v", rep)
	}
}

// 소거 코드 그룹: 손상된 조각은 다른 k 조각으로 재구성해 처음의 조각 CRC 와 대조해 고친다.
func TestHealerRebuildsCorruptShard(t *testing.T) {
	nodes := make([]ecNode, 6)
	for i := range nodes {
		nodes[i] = startECNode(t)
	}
	ids := putEC(t, nodes, 5, "4+2", 2<<20+3)
	id := ids[0]
	want := shardBytes(t, nodes[2].store, id)
	flip(t, nodes[2].store, id, 77)
	markByRead(t, nodes[2].store, id)

	g := groupOf(5, "ec", 4, 2, nodes)
	g.Members[4].Up = false // 내려간 구성원은 마지막에 시도한다 — 나머지 넷으로 충분
	nodes[4].srv.Close()
	h := NewHealer(nodes[2].store, NewSyncer(nodes[2].store, "secret", slog.New(slog.DiscardHandler)),
		fakeCluster(t, g), "secret", nodes[2].srv.URL+"/", slog.New(slog.DiscardHandler))
	rep, err := h.HealOnce(context.Background())
	if err != nil || rep.Healed != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	if got := shardBytes(t, nodes[2].store, id); !bytes.Equal(got, want) {
		t.Fatal("재구성한 조각이 원래 조각과 다르다")
	}
}

// 구성원이 아닌 그룹(대체된 뒤)의 손상 사본은 건너뛴다 — 그룹 정리가 지운다.
func TestHealerSkipsGroupsItDoesNotBelongTo(t *testing.T) {
	nodes := []ecNode{startECNode(t), startECNode(t)}
	id, _ := put(t, nodes[0].store, 3, 1000)
	flip(t, nodes[0].store, id, 1)
	markByRead(t, nodes[0].store, id)
	h := NewHealer(nodes[0].store, NewSyncer(nodes[0].store, "secret", slog.New(slog.DiscardHandler)),
		fakeCluster(t, groupOf(3, "replica", 0, 0, nodes[1:])), "secret", nodes[0].srv.URL, slog.New(slog.DiscardHandler))
	if rep, err := h.HealOnce(context.Background()); err != nil || rep.Skipped != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
}

func farFuture() time.Time { return time.Now().Add(time.Hour) }
