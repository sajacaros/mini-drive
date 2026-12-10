package cluster

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 하트비트는 가상 클러스터 맵의 위치(dc·host)와 볼륨 파일(교재 그림 9 의 Partition)을 싣는다(spec 6.5절).
func TestHeartbeatCarriesLocationAndVolumes(t *testing.T) {
	st := openStore(t)
	put(t, st, 1, 1000)
	put(t, st, 2, 2000)
	var got map[string]json.RawMessage
	placement := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/heartbeat" || r.Header.Get("X-Objstore-Token") != "tok" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"drop_groups":[],"sync":[]}`))
	}))
	defer placement.Close()
	dir := t.TempDir()
	r := NewReporter(Identity{ID: "dn7", URL: "http://dn7", DC: "dc2", Host: "dn7"}, placement.URL, "tok", dir, st,
		slog.New(slog.DiscardHandler), nil)
	if err := r.beat(context.Background()); err != nil {
		t.Fatal(err)
	}
	var dc, host string
	json.Unmarshal(got["dc"], &dc)
	json.Unmarshal(got["host"], &host)
	if dc != "dc2" || host != "dn7" {
		t.Fatalf("위치 %s/%s", dc, host)
	}
	if _, ok := got["zone"]; ok {
		t.Fatal("zone 은 더 보내지 않는다")
	}
	var volumes []struct {
		ID     uint32 `json:"id"`
		Bytes  int64  `json:"bytes"`
		Blobs  int    `json:"blobs"`
		Sealed bool   `json:"sealed"`
	}
	if err := json.Unmarshal(got["volumes"], &volumes); err != nil {
		t.Fatal(err)
	}
	blobs := 0
	for _, v := range volumes {
		if v.Sealed || v.Bytes <= 0 {
			t.Fatalf("쓰기 볼륨이어야 한다 %+v", v)
		}
		blobs += v.Blobs
	}
	if len(volumes) == 0 || blobs != 2 {
		t.Fatalf("볼륨 %+v", volumes)
	}
}
