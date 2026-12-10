package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
)

// 3-4: 부호는 요청의 X-Objstore-Code 로 온다(spec 10.11절).

func ecGetCode(t *testing.T, via node, all []node, code, id, rng string) ([]byte, int) {
	t.Helper()
	req, _ := http.NewRequest("GET", via.srv.URL+"/blobs/"+id, nil)
	req.Header.Set(TokenHeader, "secret")
	req.Header.Set(ShardsHeader, shardsHeader(all))
	req.Header.Set(CodeHeader, code)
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
		return nil, -1
	}
	return body, res.StatusCode
}

func TestEightPlusFourWriteReadAndSurviveFourLostShards(t *testing.T) {
	nodes := startNodes(t, 12)
	data := payload(8<<20 + 5) // 8로 나누어떨어지지 않는 크기
	res := do(t, "PUT", nodes[0].srv.URL+"/blobs?group=11", data,
		map[string]string{ShardsHeader: shardsHeader(nodes), CodeHeader: "8+4"})
	if res.StatusCode != http.StatusCreated {
		msg, _ := io.ReadAll(res.Body)
		t.Fatalf("PUT %d %s", res.StatusCode, msg)
	}
	var pr putResponse
	json.NewDecoder(res.Body).Decode(&pr)

	shard := int64((len(data) + 7) / 8)
	var stored int64
	for i, n := range nodes {
		b, err := n.store.Get(mustID(t, pr.BlobID))
		// 3-5: 주 노드가 부호(8+4)를 조각마다 실어 보내 노드 매핑·needle v3 헤더에 남는다
		if err != nil || b.Shard == nil || b.Shard.Index != i || b.Size != shard || b.Shard.DataShards != 8 ||
			b.Shard.ParityShards != 4 {
			t.Fatalf("노드 %d 조각 %+v %v", i, b, err)
		}
		stored += b.Size
		b.Close()
	}
	if ratio := float64(stored) / float64(len(data)); ratio < 1.49 || ratio > 1.51 {
		t.Fatalf("저장 효율 %.3f 배(8+4 도 1.5 배)", ratio)
	}
	if got, status := ecGetCode(t, nodes[9], nodes, "8+4", pr.BlobID, ""); status != 200 || !bytes.Equal(got, data) {
		t.Fatalf("읽기 %d", status)
	}

	// 데이터 조각 둘(0, 5)과 패리티 둘(8, 11)을 잃는다 — 아무 4조각
	for _, i := range []int{0, 5, 8, 11} {
		nodes[i].srv.Close()
	}
	if got, status := ecGetCode(t, nodes[3], nodes, "8+4", pr.BlobID, ""); status != 200 || !bytes.Equal(got, data) {
		t.Fatalf("조각 넷을 잃고 복원 읽기 %d", status)
	}
	lo, hi := int(shard)*5-100, int(shard)*6+100 // 잃은 데이터 조각 5 에 걸친다
	got, status := ecGetCode(t, nodes[10], nodes, "8+4", pr.BlobID, fmt.Sprintf("bytes=%d-%d", lo, hi-1))
	if status != 206 || !bytes.Equal(got, data[lo:hi]) {
		t.Fatalf("복원 Range %d", status)
	}

	nodes[1].srv.Close() // 다섯째
	if _, status := ecGetCode(t, nodes[3], nodes, "8+4", pr.BlobID, ""); status != http.StatusServiceUnavailable {
		t.Fatalf("조각 다섯을 잃으면 503 이어야 한다(받은 %d)", status)
	}
}

// 부호를 조각 수로 짐작하지 않는다: 12노드를 보내며 부호를 빼면(4+2 로 본다) 조각 수가 맞지 않아 거절한다.
func TestErasureRequiresCodeMatchingShardCount(t *testing.T) {
	nodes := startNodes(t, 12)
	for _, code := range []string{"", "4+2", "6+6x", "0+4"} {
		hdr := map[string]string{ShardsHeader: shardsHeader(nodes)}
		if code != "" {
			hdr[CodeHeader] = code
		}
		res := do(t, "PUT", nodes[0].srv.URL+"/blobs?group=11", payload(1000), hdr)
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("부호 %q: %d", code, res.StatusCode)
		}
	}
	// 6+6 이면 12노드가 맞다 — 부호는 헤더가 정한다
	res := do(t, "PUT", nodes[0].srv.URL+"/blobs?group=11", payload(1000),
		map[string]string{ShardsHeader: shardsHeader(nodes), CodeHeader: "6+6"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("6+6 %d", res.StatusCode)
	}
}

// 구성원 자리에 다른 번호의 조각을 가진 노드가 있으면(자리가 바뀐 뒤 남은 옛 조각) 그 조각을 쓰지 않고 복원한다 —
// 번호 없이 이어 붙이면 틀린 바이트를 200 으로 준다.
func TestErasureReadIgnoresShardOfAnotherPosition(t *testing.T) {
	nodes := startNodes(t, 12)
	data := payload(2<<20 + 9)
	res := do(t, "PUT", nodes[0].srv.URL+"/blobs?group=11", data,
		map[string]string{ShardsHeader: shardsHeader(nodes), CodeHeader: "8+4"})
	var pr putResponse
	json.NewDecoder(res.Body).Decode(&pr)
	members := append([]node{}, nodes...)
	members[1] = nodes[0] // 자리 1 에 조각 0 을 가진 노드
	for _, via := range []int{0, 1, 4} {
		got, status := ecGetCode(t, members[via], members, "8+4", pr.BlobID, "")
		if status != 200 || !bytes.Equal(got, data) {
			t.Fatalf("경유 %d: %d 같음=%v", via, status, bytes.Equal(got, data))
		}
	}
}
