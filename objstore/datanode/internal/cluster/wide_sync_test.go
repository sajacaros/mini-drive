package cluster

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/server"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
)

func ecRequestCode(t *testing.T, method, url string, body []byte, shards []string, code string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, url, bytes.NewReader(body))
	req.Header.Set("X-Objstore-Token", "secret")
	req.Header.Set(server.ShardsHeader, strings.Join(shards, ","))
	req.Header.Set(server.CodeHeader, code)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// 8+4 그룹의 대체 구성원은 다른 조각 8개를 읽어 자기 조각을 재구성한다 — 잃은 조각과 바이트 단위로 같고,
// 읽은 양은 만든 양의 8배다(교재: 소거 코드의 복구 비용).
func TestReplacementMemberRebuildsWideShard(t *testing.T) {
	nodes := make([]ecNode, 12)
	for i := range nodes {
		nodes[i] = startECNode(t)
	}
	var ids []store.BlobID
	var blobs [][]byte
	for _, size := range []int{9<<20 + 3, 8 << 20, 5} {
		data := make([]byte, size)
		rand.Read(data)
		res := ecRequestCode(t, "PUT", nodes[0].srv.URL+"/blobs?group=8", data, urlsOf(nodes), "8+4")
		if res.StatusCode != http.StatusCreated {
			t.Fatalf("PUT %d", res.StatusCode)
		}
		var pr struct {
			BlobID string `json:"blob_id"`
		}
		json.NewDecoder(res.Body).Decode(&pr)
		id, _ := store.ParseBlobID(pr.BlobID)
		ids = append(ids, id)
		blobs = append(blobs, data)
	}
	const lostShard = 6 // 데이터 조각
	lost := map[store.BlobID][]byte{}
	for _, id := range ids {
		lost[id] = shardBytes(t, nodes[lostShard].store, id)
	}
	nodes[lostShard].srv.Close()

	replacement := startECNode(t)
	members := urlsOf(nodes)
	members[lostShard] = replacement.srv.URL
	sy := NewSyncer(replacement.store, "secret", slog.New(slog.DiscardHandler))
	sy.Apply(context.Background(), HeartbeatReply{Sync: []SyncInstruction{{Group: 8, Source: nodes[0].srv.URL,
		Scheme: "ec", DataShards: 8, ParityShards: 4, Shard: lostShard, Members: members}}})
	waitSynced(t, sy, 8)

	for _, id := range ids {
		if !bytes.Equal(shardBytes(t, replacement.store, id), lost[id]) {
			t.Fatalf("재구성한 조각이 잃은 조각과 다르다 (%s)", id)
		}
	}
	// 복구 비용: 재구성 중 읽은 양 ÷ 만든 양 = k = 8
	st, err := sy.pull(context.Background(), SyncInstruction{Group: 8, Source: nodes[0].srv.URL, Scheme: "ec",
		DataShards: 8, ParityShards: 4, Shard: lostShard, Members: members})
	if err != nil || st.skipped != len(ids) {
		t.Fatalf("다시 돌리면 다 건너뛴다 %+v %v", st, err)
	}

	// 재구성한 조각을 포함해 다시 네 조각을 잃어도 읽힌다
	for _, i := range []int{0, 1, 2, 9} {
		nodes[i].srv.Close()
	}
	for i, id := range ids {
		res := ecRequestCode(t, "GET", nodes[11].srv.URL+"/blobs/"+id.String(), nil, members, "8+4")
		got, _ := io.ReadAll(res.Body)
		if res.StatusCode != 200 || !bytes.Equal(got, blobs[i]) {
			t.Fatalf("blob %d: 재구성 조각 포함 복원 읽기 %d", i, res.StatusCode)
		}
	}
}

func TestWideRebuildCostIsEightTimesTheShard(t *testing.T) {
	nodes := make([]ecNode, 12)
	for i := range nodes {
		nodes[i] = startECNode(t)
	}
	data := make([]byte, 16<<20)
	rand.Read(data)
	res := ecRequestCode(t, "PUT", nodes[0].srv.URL+"/blobs?group=8", data, urlsOf(nodes), "8+4")
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("PUT %d", res.StatusCode)
	}
	nodes[3].srv.Close()
	replacement := startECNode(t)
	members := urlsOf(nodes)
	members[3] = replacement.srv.URL
	sy := NewSyncer(replacement.store, "secret", slog.New(slog.DiscardHandler))
	st, err := sy.pull(context.Background(), SyncInstruction{Group: 8, Source: nodes[0].srv.URL, Scheme: "ec",
		DataShards: 8, ParityShards: 4, Shard: 3, Members: members})
	if err != nil || st.stored != 2<<20 {
		t.Fatalf("%+v %v", st, err)
	}
	if cost := float64(st.fetched) / float64(st.stored); cost != 8 {
		t.Fatalf("복구 비용 %.2f 배(8 이어야 한다)", cost)
	}
}

// 지시가 부호와 맞지 않으면(구성원 수) 재구성하지 않는다.
func TestWideRebuildRejectsMismatchedInstruction(t *testing.T) {
	nodes := make([]ecNode, 6)
	for i := range nodes {
		nodes[i] = startECNode(t)
	}
	res := ecRequestCode(t, "PUT", nodes[0].srv.URL+"/blobs?group=8", []byte("hello world"), urlsOf(nodes), "4+2")
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("PUT %d", res.StatusCode)
	}
	sy := NewSyncer(startECNode(t).store, "secret", slog.New(slog.DiscardHandler))
	if _, err := sy.pull(context.Background(), SyncInstruction{Group: 8, Source: nodes[0].srv.URL, Scheme: "ec",
		DataShards: 8, ParityShards: 4, Shard: 1, Members: urlsOf(nodes)}); err == nil {
		t.Fatal("8+4 지시에 구성원 6개를 받아들였다")
	}
}

// 대체로 빠졌던 옛 구성원이 돌아와 같은 그룹의 다른 자리 대체가 되면, 남아 있던 옛 조각(다른 번호)을 건너뛰지 않고
// 그 자리 조각을 새로 만든다(E2E 에서 발견: 조각 0 을 가진 노드가 자리 1 을 맡아 조각 0 바이트를 조각 1 로 내주었다).
func TestReturningMemberInAnotherPositionRebuildsThatShard(t *testing.T) {
	nodes := make([]ecNode, 12)
	for i := range nodes {
		nodes[i] = startECNode(t)
	}
	data := make([]byte, 3<<20+11)
	rand.Read(data)
	res := ecRequestCode(t, "PUT", nodes[0].srv.URL+"/blobs?group=8", data, urlsOf(nodes), "8+4")
	var pr struct {
		BlobID string `json:"blob_id"`
	}
	json.NewDecoder(res.Body).Decode(&pr)
	id, _ := store.ParseBlobID(pr.BlobID)
	want1 := shardBytes(t, nodes[1].store, id)

	// 자리 0 은 이미 다른 노드(spare)가 맡았고, 옛 자리 0 노드(nodes[0], 조각 0 을 아직 가짐)가 자리 1 의 대체가 된다
	spare := startECNode(t)
	members := urlsOf(nodes)
	members[0] = spare.srv.URL
	sy0 := NewSyncer(spare.store, "secret", slog.New(slog.DiscardHandler))
	sy0.Apply(context.Background(), HeartbeatReply{Sync: []SyncInstruction{{Group: 8, Source: nodes[2].srv.URL,
		Scheme: "ec", DataShards: 8, ParityShards: 4, Shard: 0, Members: members}}})
	waitSynced(t, sy0, 8)
	nodes[1].srv.Close()
	members[1] = nodes[0].srv.URL
	sy := NewSyncer(nodes[0].store, "secret", slog.New(slog.DiscardHandler))
	sy.Apply(context.Background(), HeartbeatReply{Sync: []SyncInstruction{{Group: 8, Source: nodes[2].srv.URL,
		Scheme: "ec", DataShards: 8, ParityShards: 4, Shard: 1, Members: members}}})
	waitSynced(t, sy, 8)

	if got := shardBytes(t, nodes[0].store, id); !bytes.Equal(got, want1) {
		t.Fatal("자리 1 의 조각이 원래 조각 1 과 다르다(옛 조각 0 을 그대로 두었다)")
	}
	res = ecRequestCode(t, "GET", nodes[5].srv.URL+"/blobs/"+id.String(), nil, members, "8+4")
	got, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 || !bytes.Equal(got, data) {
		t.Fatalf("읽기 %d 같음=%v", res.StatusCode, bytes.Equal(got, data))
	}
}

// 재구성 중 함께 내려간 구성원은 blob 마다 기다리지 않는다 — 한 번 닿지 못한 자리는 다음 blob 부터 마지막에 시도한다.
func TestRebuildRemembersUnreachableMembers(t *testing.T) {
	nodes := make([]ecNode, 6)
	for i := range nodes {
		nodes[i] = startECNode(t)
	}
	const blobs = 10
	for i := 0; i < blobs; i++ {
		data := make([]byte, 4096)
		rand.Read(data)
		ecRequestCode(t, "PUT", nodes[0].srv.URL+"/blobs?group=8", data, urlsOf(nodes), "4+2").Body.Close()
	}
	// 조각 0 자리는 대체 중, 조각 1 자리는 함께 내려가 닿는 데 오래 걸린다(멈춘 컨테이너의 연결 제한)
	const stall = 200 * time.Millisecond
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(stall)
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(slow.Close)
	replacement := startECNode(t)
	members := urlsOf(nodes)
	members[0], members[1] = replacement.srv.URL, slow.URL
	sy := NewSyncer(replacement.store, "secret", slog.New(slog.DiscardHandler))
	began := time.Now()
	st, err := sy.pull(context.Background(), SyncInstruction{Group: 8, Source: nodes[2].srv.URL, Scheme: "ec",
		DataShards: 4, ParityShards: 2, Shard: 0, Members: members})
	if err != nil || st.copied != blobs {
		t.Fatalf("%+v %v", st, err)
	}
	if took := time.Since(began); took > 3*stall {
		t.Fatalf("내려간 구성원을 blob 마다 기다렸다(%v)", took)
	}
}
