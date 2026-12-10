package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
)

// flipAt 은 blob 데이터의 at 번째 바이트를 뒤집는다(디스크 손상 흉내).
func flipAt(t *testing.T, st *store.Store, id string, at int64) {
	t.Helper()
	path, start, err := st.Locate(mustID(t, id))
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b := make([]byte, 1)
	f.ReadAt(b, start+at)
	b[0] ^= 0xff
	f.WriteAt(b, start+at)
}

// 작은 blob 이 손상되면 바이트를 한 개도 보내지 않고 500 + 손상 표시로 답한다(Range 여도 전체를 검증).
func TestCorruptSmallBlobAnsweredBeforeAnyByte(t *testing.T) {
	n := startNode(t)
	data := payload(300 << 10)
	res := do(t, "PUT", n.srv.URL+"/blobs", data, nil)
	var pr putResponse
	json.NewDecoder(res.Body).Decode(&pr)

	got, status := readBlob(t, n, pr.BlobID)
	if status != 200 || !bytes.Equal(got, data) {
		t.Fatalf("성한 blob %d", status)
	}
	flipAt(t, n.store, pr.BlobID, 200<<10)

	for _, rng := range []string{"bytes=0-99", "", "bytes=0-307199"} { // 손상 바이트 밖 범위, 전체, 전체를 덮는 범위
		res := do(t, "GET", n.srv.URL+"/blobs/"+pr.BlobID, nil, map[string]string{"Range": rng})
		body, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusInternalServerError || res.Header.Get(CorruptHeader) != "1" ||
			bytes.Contains(body, data[:100]) {
			t.Fatalf("Range %q: %d %q 손상=%q", rng, res.StatusCode, body[:min(len(body), 80)], res.Header.Get(CorruptHeader))
		}
	}
}

// 큰 blob(검증 상한 초과)은 흘려보내고, 전체를 읽으면 끝에서 손상을 알아 응답을 끊는다. 다음 요청부터는 손상 표시로 거절.
// 새 blob 은 상한을 넘을 수 없으므로(spec 4.4절) 스트라이프 전에 쓰인 blob 처럼 저장 엔진에 바로 넣는다.
func TestCorruptLargeBlobCutAndMarked(t *testing.T) {
	st, _, err := store.Open(t.TempDir(), store.Options{VerifyMax: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	n := nodeWith(t, st)
	data := payload(256 << 10)
	info, err := st.Put(1, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	pr := putResponse{BlobID: info.ID.String()}
	flipAt(t, st, pr.BlobID, 100)

	if _, status := readBlob(t, n, pr.BlobID); status != -1 && status != 200 {
		t.Fatalf("상태 %d", status)
	}
	res := do(t, "GET", n.srv.URL+"/blobs/"+pr.BlobID, nil, nil)
	if res.StatusCode != http.StatusInternalServerError || res.Header.Get(CorruptHeader) != "1" {
		t.Fatalf("끊은 뒤에도 손상 표시가 없다: %d", res.StatusCode)
	}
}

// 소거 코드: 조각 하나가 손상되면(원격 조각이든 코디네이터 자신의 조각이든) 다른 k 조각으로 복원해 원래 바이트를 준다.
func TestErasureReadReconstructsAroundCorruptShards(t *testing.T) {
	nodes := startNodes(t, 6)
	data := payload(2<<20 + 5)
	res := do(t, "PUT", nodes[0].srv.URL+"/blobs?group=5", data, map[string]string{ShardsHeader: shardsHeader(nodes)})
	var pr putResponse
	json.NewDecoder(res.Body).Decode(&pr)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("PUT %d", res.StatusCode)
	}
	flipAt(t, nodes[1].store, pr.BlobID, 10) // 데이터 조각 1(원격)
	flipAt(t, nodes[0].store, pr.BlobID, 20) // 데이터 조각 0(코디네이터 자신)

	got, status := ecGet(t, nodes[0], nodes, pr.BlobID, "")
	if status != 200 || !bytes.Equal(got, data) {
		t.Fatalf("손상 조각 둘을 두고 읽기 %d, 같음=%v", status, bytes.Equal(got, data))
	}
	shard := (len(data) + 3) / 4
	got, status = ecGet(t, nodes[3], nodes, pr.BlobID, fmt.Sprintf("bytes=%d-%d", shard-5, shard+5))
	if status != 206 || !bytes.Equal(got, data[shard-5:shard+6]) {
		t.Fatalf("조각 0·1 경계 Range %d", status)
	}
	// 두 조각 모두 손상 표시가 남았다 — 원격 조각은 Raw 요청에 손상으로 답한다
	for _, i := range []int{0, 1} {
		if _, err := nodes[i].store.Get(mustID(t, pr.BlobID)); err == nil {
			t.Fatalf("노드 %d 조각에 손상 표시가 없다", i)
		}
	}
	// 손상 조각이 하나 더(패리티 포함 m=2 초과) 생기면 복원할 수 없다 — 깔끔한 503
	flipAt(t, nodes[2].store, pr.BlobID, 30)
	if _, status := ecGet(t, nodes[3], nodes, pr.BlobID, ""); status != http.StatusServiceUnavailable {
		t.Fatalf("조각 셋 손상인데 %d", status)
	}
}

func nodeWith(t *testing.T, st *store.Store) node {
	t.Helper()
	srv := httptest.NewServer(New(st, "secret", slog.New(slog.DiscardHandler)))
	t.Cleanup(func() { srv.Close(); st.Close() })
	return node{srv: srv, store: st}
}
