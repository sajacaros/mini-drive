package placement

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
)

const TokenHeader = "X-Objstore-Token"

// Handler 는 배치 서비스 HTTP API 다. 호출자는 데이터 노드(하트비트)와 API 서비스(맵·배정)다.
//
//	POST /heartbeat   데이터 노드 상태(id·url·dc·host·용량·그룹별 blob 수·볼륨) → {"drop_groups":[...], "sync":[{"group","source", 소거 코드면 "scheme","data_shards","parity_shards","shard","members"}]}
//	GET  /cluster     클러스터 맵(그룹·구성원·DC 분포, 노드, 나무 Root → DC → Host → Partition, 쏠림)
//	POST /assign      ?size= 의 blob 을 쓸 그룹 → {"group","scheme","primary","replicas","members"} +
//	                  소거 코드면 {"data_shards","parity_shards"}. 없으면 503
//	POST /suspect     {"urls":[...], "reporter":"dn3"} 데이터 경로가 닿지 못한 노드. 배치 서비스가 /health 를 직접
//	                  찔러 보고(최대 1초) 자기도 닿지 못하면 다음 하트비트까지 의심으로 표시한다 → {"suspected": n}.
//	                  쓰기 실패면 "group": id 를 함께 싣는다 — 탐침과 상관없이 그 그룹을 PLACEMENT_WRITE_COOLDOWN 동안
//	                  쓰기 배정에서 뺀다(그룹 쉼) → {"suspected": n, "cooled": true}
//	GET  /health      인증 없음
func Handler(s *Service, token string, log *slog.Logger) http.Handler {
	h := &handler{s: s, token: token, log: log}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, map[string]string{"status": "ok"}) })
	mux.HandleFunc("POST /heartbeat", h.auth(h.heartbeat))
	mux.HandleFunc("GET /cluster", h.auth(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, s.Map()) }))
	mux.HandleFunc("POST /assign", h.auth(h.assign))
	mux.HandleFunc("POST /suspect", h.auth(h.suspect))
	return mux
}

type handler struct {
	s     *Service
	token string
	log   *slog.Logger
}

func (h *handler) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.token != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get(TokenHeader)), []byte(h.token)) != 1 {
			writeError(w, http.StatusUnauthorized, "토큰이 없거나 틀렸다")
			return
		}
		next(w, r)
	}
}

type heartbeatRequest struct {
	ID   string `json:"id"`
	URL  string `json:"url"`
	DC   string `json:"dc"`
	Host string `json:"host"`
	// Zone 은 3-8 전 데이터 노드의 장애 도메인이다. dc 가 없을 때만 DC 로 읽는다(배포 중 섞여 도는 동안)
	Zone          string         `json:"zone"`
	CapacityBytes uint64         `json:"capacity_bytes"`
	FreeBytes     uint64         `json:"free_bytes"`
	Groups        map[string]int `json:"groups"`
	SyncedGroups  []uint32       `json:"synced_groups"`
	Volumes       []VolumeView   `json:"volumes"`
}

func (h *handler) heartbeat(w http.ResponseWriter, r *http.Request) {
	var req heartbeatRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "하트비트 JSON 이 올바르지 않다")
		return
	}
	groups := map[uint32]int{}
	for k, v := range req.Groups {
		g, err := strconv.ParseUint(k, 10, 32)
		if err != nil {
			writeError(w, http.StatusBadRequest, "그룹 id 가 숫자가 아니다: "+k)
			return
		}
		groups[uint32(g)] = v
	}
	if req.DC == "" {
		req.DC = req.Zone
	}
	reply, err := h.s.Heartbeat(HeartbeatReport{ID: req.ID, URL: req.URL, DC: req.DC, Host: req.Host,
		CapacityBytes: req.CapacityBytes, FreeBytes: req.FreeBytes, Groups: groups, SyncedGroups: req.SyncedGroups,
		Volumes: req.Volumes})
	if err != nil {
		h.log.Error("하트비트 처리 실패", "node", req.ID, "err", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, reply)
}

func (h *handler) assign(w http.ResponseWriter, r *http.Request) {
	size, _ := strconv.ParseInt(r.URL.Query().Get("size"), 10, 64)
	a, err := h.s.Assign(size)
	if errors.Is(err, ErrNoWritableGroup) {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if a.Replicas == nil {
		a.Replicas = []string{}
	}
	body := map[string]any{"group": a.Group, "scheme": a.Scheme, "primary": a.Primary, "replicas": a.Replicas,
		"members": a.Members}
	if a.Scheme == SchemeEC {
		body["data_shards"], body["parity_shards"] = a.Code.K, a.Code.M
	}
	writeJSON(w, body)
}

func (h *handler) suspect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URLs     []string `json:"urls"`
		Reporter string   `json:"reporter"`
		Group    *uint32  `json:"group"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "JSON 이 올바르지 않다")
		return
	}
	if len(req.URLs) > 64 {
		writeError(w, http.StatusBadRequest, "주소가 너무 많다")
		return
	}
	if req.Reporter == "" {
		req.Reporter = "unknown"
	}
	out := map[string]any{}
	if req.Group != nil {
		// 쓰기 실패 — 먼저(탐침을 기다리지 않고) 그룹을 쉬게 한다
		out["cooled"] = h.s.CoolGroup(*req.Group, req.Reporter)
	}
	out["suspected"] = h.s.Report(req.Reporter, req.URLs)
	writeJSON(w, out)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
