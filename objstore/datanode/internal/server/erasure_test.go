package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func startNodes(t *testing.T, n int) []node {
	nodes := make([]node, n)
	for i := range nodes {
		nodes[i] = startNode(t)
	}
	return nodes
}

func shardsHeader(nodes []node) string {
	urls := make([]string, len(nodes))
	for i, n := range nodes {
		urls[i] = n.srv.URL
	}
	return strings.Join(urls, ",")
}

func ecGet(t *testing.T, via node, all []node, id, rng string) ([]byte, int) {
	t.Helper()
	req, _ := http.NewRequest("GET", via.srv.URL+"/blobs/"+id, nil)
	req.Header.Set(TokenHeader, "secret")
	req.Header.Set(ShardsHeader, shardsHeader(all))
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, 0
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, -1 // 응답 도중 끊김
	}
	return body, res.StatusCode
}

func TestErasureWriteSpreadsShardsAndReadsBack(t *testing.T) {
	nodes := startNodes(t, 6)
	data := payload(10<<20 + 3) // 4로 나누어떨어지지 않는 크기(끝 조각 0 채움)
	res := do(t, "PUT", nodes[0].srv.URL+"/blobs?group=9", data, map[string]string{ShardsHeader: shardsHeader(nodes)})
	if res.StatusCode != http.StatusCreated {
		msg, _ := io.ReadAll(res.Body)
		t.Fatalf("PUT %d %s", res.StatusCode, msg)
	}
	var pr putResponse
	json.NewDecoder(res.Body).Decode(&pr)
	if pr.Size != int64(len(data)) {
		t.Fatalf("%+v", pr)
	}

	var stored int64
	for i, n := range nodes {
		b, err := n.store.Get(mustID(t, pr.BlobID))
		if err != nil || b.Shard == nil || b.Shard.Index != i || b.Shard.LogicalSize != int64(len(data)) {
			t.Fatalf("노드 %d 조각 %+v %v", i, b, err)
		}
		stored += b.Size
		b.Close()
	}
	if ratio := float64(stored) / float64(len(data)); ratio < 1.49 || ratio > 1.51 {
		t.Fatalf("저장 효율 %.3f 배(1.5 배여야 한다)", ratio)
	}

	for _, via := range []int{0, 3, 5} { // 데이터 조각 주인·패리티 주인 누구에게 물어도 원래 바이트
		got, status := ecGet(t, nodes[via], nodes, pr.BlobID, "")
		if status != 200 || !bytes.Equal(got, data) {
			t.Fatalf("노드 %d 경유 읽기 %d", via, status)
		}
	}
	shard := (len(data) + 3) / 4
	lo, hi := shard-10, 2*shard+10 // 조각 0·1·2 에 걸치는 범위
	got, status := ecGet(t, nodes[4], nodes, pr.BlobID, fmt.Sprintf("bytes=%d-%d", lo, hi-1))
	if status != 206 || !bytes.Equal(got, data[lo:hi]) {
		t.Fatalf("조각 경계를 넘는 Range %d", status)
	}
}

func TestErasureReadSurvivesTwoLostShardsButNotThree(t *testing.T) {
	nodes := startNodes(t, 6)
	data := payload(3<<20 + 1)
	res := do(t, "PUT", nodes[0].srv.URL+"/blobs?group=9", data, map[string]string{ShardsHeader: shardsHeader(nodes)})
	var pr putResponse
	json.NewDecoder(res.Body).Decode(&pr)

	nodes[0].srv.Close() // 데이터 조각 0
	nodes[2].srv.Close() // 데이터 조각 2
	got, status := ecGet(t, nodes[5], nodes, pr.BlobID, "")
	if status != 200 || !bytes.Equal(got, data) {
		t.Fatalf("조각 둘을 잃고 복원 읽기 %d, 같음=%v", status, bytes.Equal(got, data))
	}
	got, status = ecGet(t, nodes[4], nodes, pr.BlobID, "bytes=100-199")
	if status != 206 || !bytes.Equal(got, data[100:200]) {
		t.Fatalf("복원 Range %d", status)
	}

	nodes[1].srv.Close() // 셋째
	if _, status := ecGet(t, nodes[5], nodes, pr.BlobID, ""); status != http.StatusServiceUnavailable {
		t.Fatalf("조각 셋을 잃으면 본문을 보내기 전에 503 이어야 한다(받은 %d)", status)
	}
}

func TestErasureWriteFailsWholeWhenANodeIsDown(t *testing.T) {
	nodes := startNodes(t, 6)
	nodes[3].srv.Close()
	res := do(t, "PUT", nodes[0].srv.URL+"/blobs?group=9", payload(2<<20), map[string]string{ShardsHeader: shardsHeader(nodes)})
	if res.StatusCode != http.StatusBadGateway {
		t.Fatalf("%d", res.StatusCode)
	}
	var failure struct {
		FailedReplicas []string `json:"failed_replicas"`
	}
	json.NewDecoder(res.Body).Decode(&failure)
	if len(failure.FailedReplicas) != 1 || failure.FailedReplicas[0] != nodes[3].srv.URL {
		t.Fatalf("%+v", failure)
	}
	for i, n := range nodes {
		if i == 3 {
			continue
		}
		if st, _ := n.store.Stats(); st.LiveBlobs != 0 {
			t.Fatalf("노드 %d 에 조각이 남았다 %+v", i, st)
		}
	}
}

func TestErasureEmptyBlob(t *testing.T) {
	nodes := startNodes(t, 6)
	res := do(t, "PUT", nodes[0].srv.URL+"/blobs?group=9", []byte{}, map[string]string{ShardsHeader: shardsHeader(nodes)})
	var pr putResponse
	json.NewDecoder(res.Body).Decode(&pr)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("%d", res.StatusCode)
	}
	if got, status := ecGet(t, nodes[2], nodes, pr.BlobID, ""); status != 200 || len(got) != 0 {
		t.Fatalf("%d %d", status, len(got))
	}
}

// 닿지 않는다고 알려진 조각은 바로 읽으려 하지 않는다 — 멈춘 노드의 이름 풀이를 기다리지 않게.
func TestErasureReadSkipsKnownUnavailableShards(t *testing.T) {
	nodes := startNodes(t, 6)
	data := payload(2<<20 + 5)
	res := do(t, "PUT", nodes[0].srv.URL+"/blobs?group=9", data, map[string]string{ShardsHeader: shardsHeader(nodes)})
	var pr putResponse
	json.NewDecoder(res.Body).Decode(&pr)

	calls := map[int]int{}
	for i := range nodes {
		i := i
		inner := nodes[i].srv.Config.Handler
		nodes[i].srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Objstore-Raw") != "" {
				calls[i]++
			}
			inner.ServeHTTP(w, r)
		})
	}
	req, _ := http.NewRequest("GET", nodes[5].srv.URL+"/blobs/"+pr.BlobID, nil)
	req.Header.Set(TokenHeader, "secret")
	req.Header.Set(ShardsHeader, shardsHeader(nodes))
	req.Header.Set("X-Objstore-Shards-Unavailable", "1")
	got, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(got.Body)
	if got.StatusCode != 200 || !bytes.Equal(body, data) {
		t.Fatalf("%d", got.StatusCode)
	}
	if calls[1] != 0 {
		t.Fatalf("닿지 않는다고 알린 조각 1 을 %d 번 불렀다", calls[1])
	}
}
