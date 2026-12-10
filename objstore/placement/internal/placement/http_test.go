package placement

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestHTTPHeartbeatClusterAssign(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "p.db"), Config{DesiredGroups: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ts := httptest.NewServer(Handler(s, "secret", slog.New(slog.DiscardHandler)))
	defer ts.Close()
	call := func(method, path string, body any) *http.Response {
		var buf bytes.Buffer
		json.NewEncoder(&buf).Encode(body)
		req, _ := http.NewRequest(method, ts.URL+path, &buf)
		req.Header.Set(TokenHeader, "secret")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := call("POST", "/assign", nil); res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("노드 없이 배정 %d", res.StatusCode)
	}
	for i, dc := range []string{"a", "b"} {
		res := call("POST", "/heartbeat", map[string]any{"id": "dn" + dc, "url": "http://dn" + dc, "dc": dc,
			"host": "host-" + dc, "groups": map[string]int{},
			"volumes": []map[string]any{{"id": 1, "bytes": 4096, "blobs": 2, "sealed": false}}})
		if res.StatusCode != 200 {
			t.Fatalf("하트비트 %d: %d", i, res.StatusCode)
		}
	}
	// 3-8 전 데이터 노드는 zone 만 보낸다 — DC 로 읽는다
	if res := call("POST", "/heartbeat", map[string]any{"id": "dnc", "url": "http://dnc", "zone": "c",
		"groups": map[string]int{}}); res.StatusCode != 200 {
		t.Fatalf("옛 하트비트 %d", res.StatusCode)
	}
	var assigned struct {
		Group    uint32   `json:"group"`
		Primary  string   `json:"primary"`
		Replicas []string `json:"replicas"`
	}
	json.NewDecoder(call("POST", "/assign", nil).Body).Decode(&assigned)
	if assigned.Group != 1 || assigned.Primary == "" || len(assigned.Replicas) != 2 {
		t.Fatalf("%+v", assigned)
	}
	var cm ClusterMap
	json.NewDecoder(call("GET", "/cluster", nil).Body).Decode(&cm)
	if len(cm.Nodes) != 3 || len(cm.Groups) != 1 || !cm.Groups[0].Writable {
		t.Fatalf("%+v", cm)
	}
	if n := cm.Nodes[0]; n.DC != "a" || n.Host != "host-a" || cm.Nodes[2].DC != "c" || cm.Nodes[2].Host != "dnc" {
		t.Fatalf("노드 위치 %+v", cm.Nodes)
	}
	if len(cm.Tree.DCs) != 3 || cm.Tree.DCs[0].Hosts[0].Name != "host-a" ||
		len(cm.Tree.DCs[0].Hosts[0].Partitions) != 1 || cm.Tree.DCs[0].Hosts[0].Partitions[0].Blobs != 2 {
		t.Fatalf("나무 %+v", cm.Tree)
	}
	if g := cm.Groups[0]; g.DCCap != 2 || len(g.DCs) != 3 || g.DCViolation {
		t.Fatalf("그룹 DC 분포 %+v", g)
	}
	req, _ := http.NewRequest("GET", ts.URL+"/cluster", nil)
	if res, _ := http.DefaultClient.Do(req); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("토큰 없이 %d", res.StatusCode)
	}
}
