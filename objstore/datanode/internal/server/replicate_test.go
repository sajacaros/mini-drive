package server

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
)

type node struct {
	srv   *httptest.Server
	store *store.Store
}

func startNode(t *testing.T) node {
	t.Helper()
	st, _, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(st, "secret", slog.New(slog.DiscardHandler)))
	t.Cleanup(func() { srv.Close(); st.Close() })
	return node{srv: srv, store: st}
}

func payload(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func readBlob(t *testing.T, n node, id string) ([]byte, int) {
	t.Helper()
	res := do(t, "GET", n.srv.URL+"/blobs/"+id, nil, nil)
	body, _ := io.ReadAll(res.Body)
	return body, res.StatusCode
}

func TestPrimaryReplicatesToSecondaries(t *testing.T) {
	primary, a, b := startNode(t), startNode(t), startNode(t)
	data := payload(3 << 20)
	res := do(t, "PUT", primary.srv.URL+"/blobs?group=5", data,
		map[string]string{ReplicasHeader: a.srv.URL + ", " + b.srv.URL})
	if res.StatusCode != http.StatusCreated {
		msg, _ := io.ReadAll(res.Body)
		t.Fatalf("PUT %d %s", res.StatusCode, msg)
	}
	var pr putResponse
	json.NewDecoder(res.Body).Decode(&pr)
	if pr.Group != 5 {
		t.Fatalf("group %d", pr.Group)
	}
	for _, n := range []node{primary, a, b} {
		got, status := readBlob(t, n, pr.BlobID)
		if status != 200 || !bytes.Equal(got, data) {
			t.Fatalf("사본 %s: %d", n.srv.URL, status)
		}
		var listed listResponse
		json.NewDecoder(do(t, "GET", n.srv.URL+"/blobs?group=5", nil, nil).Body).Decode(&listed)
		if len(listed.Blobs) != 1 || listed.Blobs[0].CRC32C != pr.CRC32C {
			t.Fatalf("그룹 목록 %+v", listed)
		}
	}
}

// 빈 객체(0 바이트)도 사본까지 써져야 한다 — 전에는 사본 요청이 chunked 로 나가 411 로 실패했다.
func TestPrimaryReplicatesEmptyBlob(t *testing.T) {
	primary, a, b := startNode(t), startNode(t), startNode(t)
	res := do(t, "PUT", primary.srv.URL+"/blobs?group=5", []byte{},
		map[string]string{ReplicasHeader: a.srv.URL + ", " + b.srv.URL})
	if res.StatusCode != http.StatusCreated {
		msg, _ := io.ReadAll(res.Body)
		t.Fatalf("PUT %d %s", res.StatusCode, msg)
	}
	var pr putResponse
	json.NewDecoder(res.Body).Decode(&pr)
	for _, n := range []node{primary, a, b} {
		got, status := readBlob(t, n, pr.BlobID)
		if status != 200 || len(got) != 0 {
			t.Fatalf("사본 %s: %d (%d 바이트)", n.srv.URL, status, len(got))
		}
	}
}

func TestFailedReplicationRollsBackEverywhere(t *testing.T) {
	primary, a := startNode(t), startNode(t)
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer dead.Close()

	res := do(t, "PUT", primary.srv.URL+"/blobs?group=2", payload(1000),
		map[string]string{ReplicasHeader: a.srv.URL + "," + dead.URL})
	if res.StatusCode != http.StatusBadGateway {
		t.Fatalf("부 노드 실패인데 %d", res.StatusCode)
	}
	var failure struct {
		FailedReplicas []string `json:"failed_replicas"`
	}
	json.NewDecoder(res.Body).Decode(&failure)
	if len(failure.FailedReplicas) != 1 || failure.FailedReplicas[0] != dead.URL {
		t.Fatalf("실패한 부 노드를 알려야 한다: %+v", failure)
	}
	for _, n := range []node{primary, a} {
		if st, _ := n.store.Stats(); st.LiveBlobs != 0 {
			t.Fatalf("%s 에 사본이 남았다: %+v", n.srv.URL, st)
		}
	}
}

func TestReplicaChecksAndIsIdempotent(t *testing.T) {
	n := startNode(t)
	id := store.NewBlobID().String()
	data := payload(100)
	put := func(crc string) int {
		return do(t, "PUT", n.srv.URL+"/blobs/"+id+"?group=3", data, map[string]string{CRCHeader: crc}).StatusCode
	}
	if code := put("12345"); code != http.StatusBadRequest {
		t.Fatalf("틀린 CRC 인데 %d", code)
	}
	res := do(t, "PUT", n.srv.URL+"/blobs/"+id+"?group=3", data, nil)
	var pr putResponse
	json.NewDecoder(res.Body).Decode(&pr)
	if res.StatusCode != http.StatusCreated || pr.BlobID != id {
		t.Fatalf("사본 저장 %d %+v", res.StatusCode, pr)
	}
	crc := json.Number(jsonNum(pr.CRC32C)).String()
	if code := put(crc); code != http.StatusCreated {
		t.Fatalf("같은 사본 재전송 %d", code)
	}
	other := payload(100)
	if code := do(t, "PUT", n.srv.URL+"/blobs/"+id+"?group=3", other, nil).StatusCode; code != http.StatusConflict {
		t.Fatalf("다른 내용인데 %d", code)
	}
	if st, _ := n.store.Stats(); st.LiveBlobs != 1 {
		t.Fatalf("사본 수 %+v", st)
	}
}

func jsonNum(v uint32) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func mustID(t *testing.T, s string) store.BlobID {
	t.Helper()
	id, err := store.ParseBlobID(s)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
