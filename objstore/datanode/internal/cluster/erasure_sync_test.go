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

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/server"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
)

type ecNode struct {
	srv   *httptest.Server
	store *store.Store
}

func startECNode(t *testing.T) ecNode {
	st := openStore(t)
	srv := httptest.NewServer(server.New(st, "secret", slog.New(slog.DiscardHandler)))
	t.Cleanup(srv.Close)
	return ecNode{srv: srv, store: st}
}

func urlsOf(nodes []ecNode) []string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = n.srv.URL
	}
	return out
}

func ecRequest(t *testing.T, method, url string, body []byte, shards []string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, url, bytes.NewReader(body))
	req.Header.Set("X-Objstore-Token", "secret")
	req.Header.Set(server.ShardsHeader, strings.Join(shards, ","))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func shardBytes(t *testing.T, st *store.Store, id store.BlobID) []byte {
	t.Helper()
	b, err := st.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	data, _ := io.ReadAll(b.Range(0, b.Size))
	return data
}

func TestReplacementMemberRebuildsItsShard(t *testing.T) {
	nodes := make([]ecNode, 6)
	for i := range nodes {
		nodes[i] = startECNode(t)
	}
	var ids []store.BlobID
	var blobs [][]byte
	for _, size := range []int{5<<20 + 7, 1 << 20, 3} {
		data := make([]byte, size)
		rand.Read(data)
		res := ecRequest(t, "PUT", nodes[0].srv.URL+"/blobs?group=7", data, urlsOf(nodes))
		var pr struct {
			BlobID string `json:"blob_id"`
		}
		json.NewDecoder(res.Body).Decode(&pr)
		id, _ := store.ParseBlobID(pr.BlobID)
		ids = append(ids, id)
		blobs = append(blobs, data)
	}
	lost := map[store.BlobID][]byte{}
	for _, id := range ids {
		lost[id] = shardBytes(t, nodes[2].store, id) // 잃어버릴 조각 2 의 원래 바이트
	}
	nodes[2].srv.Close()

	replacement := startECNode(t)
	members := urlsOf(nodes)
	members[2] = replacement.srv.URL
	sy := NewSyncer(replacement.store, "secret", slog.New(slog.DiscardHandler))
	sy.Apply(context.Background(), HeartbeatReply{Sync: []SyncInstruction{{Group: 7, Source: nodes[0].srv.URL,
		Scheme: "ec", Shard: 2, Members: members}}})
	waitSynced(t, sy, 7)

	var stored int64
	for _, id := range ids {
		got := shardBytes(t, replacement.store, id)
		if !bytes.Equal(got, lost[id]) {
			t.Fatalf("재구성한 조각이 잃은 조각과 다르다 (%s)", id)
		}
		stored += int64(len(got))
		b, _ := replacement.store.Get(id)
		if b.Shard == nil || b.Shard.Index != 2 || b.Shard.DataShards != 4 || b.Shard.ParityShards != 2 {
			t.Fatalf("조각 정보 %+v", b.Shard)
		}
		b.Close()
	}

	// 재구성한 조각으로 다시 두 조각까지 잃어도 읽힌다: 데이터 조각 0·1 을 더 잃는다
	nodes[0].srv.Close()
	nodes[1].srv.Close()
	for i, id := range ids {
		res := ecRequest(t, "GET", nodes[5].srv.URL+"/blobs/"+id.String(), nil, members)
		got, _ := io.ReadAll(res.Body)
		if res.StatusCode != 200 || !bytes.Equal(got, blobs[i]) {
			t.Fatalf("blob %d: 재구성 조각 포함 복원 읽기 %d", i, res.StatusCode)
		}
	}
	t.Logf("조각 %d 바이트를 재구성 — 읽은 양은 그 약 4 배(교재의 소거 코드 복구 비용)", stored)
}
