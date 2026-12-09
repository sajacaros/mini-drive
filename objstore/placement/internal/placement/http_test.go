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
	for i, zone := range []string{"a", "b", "c"} {
		res := call("POST", "/heartbeat", map[string]any{"id": "dn" + zone, "url": "http://dn" + zone, "zone": zone,
			"groups": map[string]int{}})
		if res.StatusCode != 200 {
			t.Fatalf("하트비트 %d: %d", i, res.StatusCode)
		}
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
	req, _ := http.NewRequest("GET", ts.URL+"/cluster", nil)
	if res, _ := http.DefaultClient.Do(req); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("토큰 없이 %d", res.StatusCode)
	}
}
