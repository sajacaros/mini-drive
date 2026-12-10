package cluster

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/ecio"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/server"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
)

// 3-6: 계획된 대체(재균형)에서는 옛 구성원이 살아 있으므로 조각을 재구성하지 않고 그대로 복사한다(spec 9절).

func putEC(t *testing.T, nodes []ecNode, group int, code string, sizes ...int) []store.BlobID {
	t.Helper()
	var ids []store.BlobID
	for _, size := range sizes {
		data := make([]byte, size)
		rand.Read(data)
		res := ecRequestCode(t, "PUT", nodes[0].srv.URL+"/blobs?group="+strconv.Itoa(group), data, urlsOf(nodes), code)
		if res.StatusCode != http.StatusCreated {
			t.Fatalf("PUT %d", res.StatusCode)
		}
		var pr struct {
			BlobID string `json:"blob_id"`
		}
		json.NewDecoder(res.Body).Decode(&pr)
		res.Body.Close()
		id, _ := store.ParseBlobID(pr.BlobID)
		ids = append(ids, id)
	}
	return ids
}

// 8+4 그룹의 한 자리를 옮긴다: 새 노드는 옛 노드의 조각을 그대로 받는다 — 바이트 일치, 복구 비용(읽은 양 ÷ 만든 양) 1.00.
func TestMoveCopiesShardDirectly(t *testing.T) {
	nodes := make([]ecNode, 12)
	for i := range nodes {
		nodes[i] = startECNode(t)
	}
	ids := putEC(t, nodes, 8, "8+4", 9<<20+3, 8<<20, 5)
	const position = 6
	target := startECNode(t)
	in := SyncInstruction{Group: 8, Source: nodes[position].srv.URL, Scheme: "ec", DataShards: 8, ParityShards: 4,
		Shard: position, Members: urlsOf(nodes), Move: true} // 그 자리는 아직 옛 노드다
	sy := NewSyncer(target.store, "secret", slog.New(slog.DiscardHandler))
	st, err := sy.pull(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if st.direct != len(ids) || st.rebuilt != 0 {
		t.Fatalf("모두 그대로 복사해야 한다 %+v", st)
	}
	if cost := float64(st.fetched) / float64(st.stored); cost != 1 {
		t.Fatalf("복구 비용 %.2f 배(1.00 이어야 한다)", cost)
	}
	for _, id := range ids {
		if !bytes.Equal(shardBytes(t, target.store, id), shardBytes(t, nodes[position].store, id)) {
			t.Fatalf("옮긴 조각이 옛 조각과 다르다 (%s)", id)
		}
		b, _ := target.store.Get(id)
		if b.Shard == nil || b.Shard.Index != position || b.Shard.DataShards != 8 || b.Shard.ParityShards != 4 {
			t.Fatalf("조각 정보 %+v", b.Shard)
		}
		b.Close()
	}
	// Syncer 로 돌려도 완료를 알린다
	sy.Apply(context.Background(), HeartbeatReply{Sync: []SyncInstruction{in}})
	waitSynced(t, sy, 8)
	t.Logf("조각 %d 개, %d 바이트 — 읽은 양 %d 바이트(1.00 배)", st.direct, st.stored, st.fetched)
}

// flakyNode 는 조각 바이트(raw GET)를 okRaw 번까지만 주고, 그다음 한 번은 본문 도중에 끊고, 그 뒤로는 503 이다 —
// 옮기는 도중에 옛 노드가 죽는 상황. 목록(GET /blobs?group=)은 계속 준다(목록을 뽑은 뒤 죽었다).
func flakyNode(t *testing.T, st *store.Store, okRaw int32) *httptest.Server {
	h := server.New(st, "secret", slog.New(slog.DiscardHandler))
	var raws atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(ecio.RawHeader) != "" {
			switch n := raws.Add(1); {
			case n == okRaw+1:
				h.ServeHTTP(&cutWriter{ResponseWriter: w, left: 100}, r)
				return
			case n > okRaw+1:
				http.Error(w, "down", http.StatusServiceUnavailable)
				return
			}
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// cutWriter 는 left 바이트를 쓴 뒤 연결을 끊는다(본문 도중의 장애). left 는 가장 작은 조각(777 바이트 blob 의 4+2 조각
// 195 바이트)보다 작아야 한다 — 크면 그 blob 이 두 번째로 오면(id 순이라 무작위) 끊기지 않고 다 가서 테스트가 흔들렸다.
type cutWriter struct {
	http.ResponseWriter
	left int
}

func (w *cutWriter) Write(p []byte) (int, error) {
	if len(p) > w.left {
		w.ResponseWriter.Write(p[:w.left])
		w.ResponseWriter.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
	w.left -= len(p)
	return w.ResponseWriter.Write(p)
}

// 옛 노드가 옮기는 도중에 죽으면(본문 도중에 끊김, 그 뒤 503) 그 blob 부터 재구성으로 넘어간다. 결과는 바이트 일치.
func TestMoveFallsBackToRebuildWhenOldMemberDies(t *testing.T) {
	nodes := make([]ecNode, 6)
	for i := range nodes {
		nodes[i] = startECNode(t)
	}
	ids := putEC(t, nodes, 9, "4+2", 2<<20, 3<<20+1, 1<<20, 777)
	const position = 1
	old := flakyNode(t, nodes[position].store, 1)
	members := urlsOf(nodes)
	members[position] = old.URL
	target := startECNode(t)
	sy := NewSyncer(target.store, "secret", slog.New(slog.DiscardHandler))
	st, err := sy.pull(context.Background(), SyncInstruction{Group: 9, Source: old.URL, Scheme: "ec", DataShards: 4,
		ParityShards: 2, Shard: position, Members: members, Move: true})
	if err != nil {
		t.Fatal(err)
	}
	if st.direct != 1 || st.rebuilt != len(ids)-1 {
		t.Fatalf("첫 blob 만 복사하고 나머지는 재구성해야 한다 %+v", st)
	}
	for _, id := range ids {
		if !bytes.Equal(shardBytes(t, target.store, id), shardBytes(t, nodes[position].store, id)) {
			t.Fatalf("조각이 다르다 (%s)", id)
		}
	}
}

// 옛 노드가 다른 자리의 조각을 내주면(번호가 다르다) 쓰지 않고 재구성한다 — 3-4 에서 찾은 데이터 손상과 같은 함정.
func TestMoveRejectsShardOfAnotherPosition(t *testing.T) {
	nodes := make([]ecNode, 6)
	for i := range nodes {
		nodes[i] = startECNode(t)
	}
	ids := putEC(t, nodes, 9, "4+2", 2<<20+5, 100)
	const position = 2
	members := urlsOf(nodes)
	members[position] = nodes[4].srv.URL // 자리 2 의 "옛 노드"가 조각 4 를 갖고 있다
	target := startECNode(t)
	sy := NewSyncer(target.store, "secret", slog.New(slog.DiscardHandler))
	st, err := sy.pull(context.Background(), SyncInstruction{Group: 9, Source: nodes[4].srv.URL, Scheme: "ec",
		DataShards: 4, ParityShards: 2, Shard: position, Members: members, Move: true})
	if err != nil {
		t.Fatal(err)
	}
	if st.direct != 0 || st.rebuilt != len(ids) {
		t.Fatalf("다른 자리 조각을 복사했다 %+v", st)
	}
	for _, id := range ids {
		if !bytes.Equal(shardBytes(t, target.store, id), shardBytes(t, nodes[position].store, id)) {
			t.Fatalf("자리 2 의 조각이 아니다 (%s)", id)
		}
	}
}

// 복제 그룹의 옮기기는 옛 노드에서 복사하고(1 배) 속도 상한을 지킨다. 평소 재복제(고장 대체)는 상한이 없다.
func TestMoveCopyIsRateLimited(t *testing.T) {
	src := openStore(t)
	srv := httptest.NewServer(server.New(src, "secret", slog.New(slog.DiscardHandler)))
	t.Cleanup(srv.Close)
	var ids []store.BlobID
	for i := 0; i < 4; i++ {
		id, _ := put(t, src, 3, 512<<10)
		ids = append(ids, id)
	}
	const rate = 4 << 20 // 2 MiB 를 4 MiB/s 로 → 약 0.5초(첫 50ms 는 거저)
	target := openStore(t)
	sy := NewSyncer(target, "secret", slog.New(slog.DiscardHandler))
	sy.moveRate.setRate(rate)
	began := time.Now()
	st, err := sy.pull(context.Background(), SyncInstruction{Group: 3, Source: srv.URL, Move: true, RateBytesPerSec: rate})
	took := time.Since(began)
	if err != nil || st.copied != len(ids) || st.fetched != st.stored {
		t.Fatalf("%+v %v", st, err)
	}
	if took < 400*time.Millisecond {
		t.Fatalf("속도 상한을 넘었다: 2 MiB 를 %v 에", took)
	}
	for _, id := range ids {
		if !bytes.Equal(read(t, target, id), read(t, src, id)) {
			t.Fatal("사본이 다르다")
		}
	}

	fast := openStore(t)
	began = time.Now()
	if _, err := NewSyncer(fast, "secret", slog.New(slog.DiscardHandler)).pull(context.Background(),
		SyncInstruction{Group: 3, Source: srv.URL}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(began); d > 300*time.Millisecond {
		t.Fatalf("고장 대체 재복제가 느리다 %v", d)
	}
	t.Logf("옮기기 2 MiB @ 4 MiB/s: %v", took.Round(time.Millisecond))
}

// 옛 노드가 본문 도중에 멈추면(죽은 컨테이너처럼 끊김도 오지 않음) 기다리지 않고 재구성으로 넘어간다.
// E2E 에서 찾음: 옮기던 옛 노드를 죽이자 본문 읽기가 TCP 가 포기할 때까지 30초 멈췄다.
func TestMoveDoesNotHangOnStalledOldMember(t *testing.T) {
	nodes := make([]ecNode, 6)
	for i := range nodes {
		nodes[i] = startECNode(t)
	}
	ids := putEC(t, nodes, 9, "4+2", 2<<20, 2<<20+9)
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
	target := startECNode(t)
	sy := NewSyncer(target.store, "secret", slog.New(slog.DiscardHandler))
	sy.stallTimeout = 300 * time.Millisecond
	began := time.Now()
	st, err := sy.pull(context.Background(), SyncInstruction{Group: 9, Source: nodes[0].srv.URL, Scheme: "ec",
		DataShards: 4, ParityShards: 2, Shard: position, Members: members, Move: true})
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Fatalf("멈춘 옛 노드를 기다렸다 %v", took)
	}
	if st.direct != 0 || st.rebuilt != len(ids) {
		t.Fatalf("%+v", st)
	}
	for _, id := range ids {
		if !bytes.Equal(shardBytes(t, target.store, id), shardBytes(t, nodes[position].store, id)) {
			t.Fatalf("조각이 다르다 (%s)", id)
		}
	}
}

// stallWriter 는 left 바이트를 보낸 뒤 release 가 닫힐 때까지 멈춘다.
type stallWriter struct {
	http.ResponseWriter
	left    int
	release chan struct{}
}

func (w *stallWriter) Write(p []byte) (int, error) {
	if len(p) > w.left {
		w.ResponseWriter.Write(p[:w.left])
		w.ResponseWriter.(http.Flusher).Flush()
		<-w.release
		panic(http.ErrAbortHandler)
	}
	w.left -= len(p)
	return w.ResponseWriter.Write(p)
}
