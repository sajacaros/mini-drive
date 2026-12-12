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
	"time"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
)

func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	st, _, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(New(st, "secret", slog.New(slog.DiscardHandler)))
	t.Cleanup(func() { ts.Close(); st.Close() })
	return ts
}

func do(t *testing.T, method, url string, body []byte, hdr map[string]string) *http.Response {
	t.Helper()
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, _ := http.NewRequest(method, url, r)
	req.Header.Set(TokenHeader, "secret")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func TestBlobLifecycle(t *testing.T) {
	ts := newServer(t)
	data := make([]byte, 5000)
	rand.Read(data)

	res := do(t, "PUT", ts.URL+"/blobs", data, nil)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("PUT %d", res.StatusCode)
	}
	var pr putResponse
	json.NewDecoder(res.Body).Decode(&pr)
	if pr.Size != 5000 || pr.BlobID == "" {
		t.Fatalf("응답 %+v", pr)
	}
	url := ts.URL + "/blobs/" + pr.BlobID

	res = do(t, "GET", url, nil, nil)
	got, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 || !bytes.Equal(got, data) {
		t.Fatalf("GET %d, 같음=%v", res.StatusCode, bytes.Equal(got, data))
	}

	cases := []struct {
		rng          string
		status       int
		start, end   int
		contentRange string
	}{
		{"bytes=0-99", 206, 0, 100, "bytes 0-99/5000"},
		{"bytes=4990-", 206, 4990, 5000, "bytes 4990-4999/5000"},
		{"bytes=-10", 206, 4990, 5000, "bytes 4990-4999/5000"},
		{"bytes=4000-99999", 206, 4000, 5000, "bytes 4000-4999/5000"},
		{"bytes=0-1,5-6", 200, 0, 5000, ""}, // 여러 범위는 무시하고 전체
	}
	for _, c := range cases {
		res := do(t, "GET", url, nil, map[string]string{"Range": c.rng})
		got, _ := io.ReadAll(res.Body)
		if res.StatusCode != c.status || !bytes.Equal(got, data[c.start:c.end]) || res.Header.Get("Content-Range") != c.contentRange {
			t.Errorf("%s: status %d, Content-Range %q, len %d", c.rng, res.StatusCode, res.Header.Get("Content-Range"), len(got))
		}
	}
	if res := do(t, "GET", url, nil, map[string]string{"Range": "bytes=5000-"}); res.StatusCode != 416 {
		t.Errorf("범위 밖: %d", res.StatusCode)
	}

	res = do(t, "HEAD", url, nil, nil)
	if res.StatusCode != 200 || res.ContentLength != 5000 {
		t.Errorf("HEAD %d %d", res.StatusCode, res.ContentLength)
	}

	if res := do(t, "DELETE", url, nil, nil); res.StatusCode != 204 {
		t.Fatalf("DELETE %d", res.StatusCode)
	}
	if res := do(t, "GET", url, nil, nil); res.StatusCode != 404 {
		t.Fatalf("삭제 후 GET %d", res.StatusCode)
	}
	if res := do(t, "DELETE", url, nil, nil); res.StatusCode != 204 {
		t.Fatalf("두 번째 DELETE %d", res.StatusCode)
	}
}

func TestAuthAndValidation(t *testing.T) {
	ts := newServer(t)

	req, _ := http.NewRequest("PUT", ts.URL+"/blobs", bytes.NewReader([]byte("x")))
	res, _ := http.DefaultClient.Do(req)
	if res.StatusCode != 401 {
		t.Fatalf("토큰 없이 %d", res.StatusCode)
	}
	res.Body.Close()

	// health 는 인증 없음
	res, _ = http.Get(ts.URL + "/health")
	if res.StatusCode != 200 {
		t.Fatalf("health %d", res.StatusCode)
	}
	res.Body.Close()

	// 길이를 모르는 본문
	pr, pw := io.Pipe()
	go func() { pw.Write([]byte("abc")); pw.Close() }()
	req, _ = http.NewRequest("PUT", ts.URL+"/blobs", pr)
	req.Header.Set(TokenHeader, "secret")
	res, _ = http.DefaultClient.Do(req)
	if res.StatusCode != http.StatusLengthRequired {
		t.Fatalf("chunked %d", res.StatusCode)
	}
	res.Body.Close()

	if res := do(t, "GET", ts.URL+"/blobs/nope", nil, nil); res.StatusCode != 404 {
		t.Fatalf("잘못된 id %d", res.StatusCode)
	}
}

func TestListCompactStats(t *testing.T) {
	ts := newServer(t)
	var ids []string
	for i := 0; i < 3; i++ {
		res := do(t, "PUT", ts.URL+"/blobs", []byte("blob-data"), nil)
		var pr putResponse
		json.NewDecoder(res.Body).Decode(&pr)
		ids = append(ids, pr.BlobID)
	}
	do(t, "DELETE", ts.URL+"/blobs/"+ids[0], nil, nil)

	var listed listResponse
	json.NewDecoder(do(t, "GET", ts.URL+"/blobs?limit=10", nil, nil).Body).Decode(&listed)
	if len(listed.Blobs) != 2 {
		t.Fatalf("목록 %d", len(listed.Blobs))
	}
	var paged listResponse
	json.NewDecoder(do(t, "GET", ts.URL+"/blobs?after="+listed.Blobs[0].BlobID, nil, nil).Body).Decode(&paged)
	if len(paged.Blobs) != 1 || paged.Blobs[0].BlobID != listed.Blobs[1].BlobID {
		t.Fatalf("after 페이지 %+v", paged)
	}
	if res := do(t, "GET", ts.URL+"/blobs?created_before=0", nil, nil); res.StatusCode != 200 {
		t.Fatalf("created_before %d", res.StatusCode)
	}

	res := do(t, "POST", ts.URL+"/compact?min_garbage_ratio=0", nil, nil)
	if res.StatusCode != 200 {
		t.Fatalf("compact %d", res.StatusCode)
	}
	if res := do(t, "POST", ts.URL+"/compact?min_garbage_ratio=2", nil, nil); res.StatusCode != 400 {
		t.Fatalf("잘못된 비율 %d", res.StatusCode)
	}
	var st map[string]any
	json.NewDecoder(do(t, "GET", ts.URL+"/stats", nil, nil).Body).Decode(&st)
	if st["live_blobs"].(float64) != 2 {
		t.Fatalf("stats %+v", st)
	}
}

func TestScrubEndpoint(t *testing.T) {
	ts := newServer(t)
	do(t, "PUT", ts.URL+"/blobs", []byte("abc"), nil)
	res := do(t, "POST", ts.URL+"/scrub", nil, nil)
	var rep map[string]any
	json.NewDecoder(res.Body).Decode(&rep)
	if res.StatusCode != 200 || rep["checked"].(float64) != 1 || rep["new_corrupt"].(float64) != 0 {
		t.Fatalf("%d %+v", res.StatusCode, rep)
	}
}

// 새 blob 은 검증 상한(VerifyMax) 이하만 받는다 — API 가 그 이하의 스트라이프로 잘라 보낸다(spec 4.4절).
// 사본·조각 받기는 막지 않는다(스트라이프 전에 쓰인 큰 blob 의 복구·옮기기).
func TestNewBlobOverVerifyMaxRejected(t *testing.T) {
	st, _, err := store.Open(t.TempDir(), store.Options{VerifyMax: 1024})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(New(st, "secret", slog.New(slog.DiscardHandler)))
	t.Cleanup(func() { ts.Close(); st.Close() })

	if res := do(t, "PUT", ts.URL+"/blobs", make([]byte, 1024), nil); res.StatusCode != http.StatusCreated {
		t.Fatalf("상한과 같은 크기 %d", res.StatusCode)
	}
	res := do(t, "PUT", ts.URL+"/blobs", make([]byte, 1025), nil)
	msg, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusRequestEntityTooLarge || !bytes.Contains(msg, []byte("스트라이프")) {
		t.Fatalf("상한 초과 %d %s", res.StatusCode, msg)
	}
	// 소거 코드 쓰기도 같은 문으로 들어온다(조각을 흩기 전에 거절)
	if res := do(t, "PUT", ts.URL+"/blobs", make([]byte, 1025),
		map[string]string{ShardsHeader: "http://a,http://b,http://c,http://d,http://e,http://f"}); res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("소거 코드 상한 초과 %d", res.StatusCode)
	}
	if n := len(mustList(t, st)); n != 1 {
		t.Fatalf("거절한 본문이 남았다: blob %d개", n)
	}
	id := store.NewBlobID()
	if res := do(t, "PUT", ts.URL+"/blobs/"+id.String(), make([]byte, 4096), nil); res.StatusCode != http.StatusCreated {
		t.Fatalf("큰 사본 받기 %d", res.StatusCode)
	}
}

func mustList(t *testing.T, st *store.Store) []store.BlobMeta {
	t.Helper()
	blobs, err := st.List(1, "", time.Now().Add(time.Hour), 100)
	if err != nil {
		t.Fatal(err)
	}
	return blobs
}
