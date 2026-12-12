// Package server 는 데이터 노드의 내부 HTTP API 다(spec/objstore-design.md 2.3절).
//
// 데이터 노드는 객체·버킷을 모르고 blob 만 안다. 호출자는 API 서비스와 다른 데이터 노드(복제·복구)다.
// blob 은 복제 그룹에 속한다(?group=, 없으면 1 — 단일 노드 시절과 같은 그룹, spec 6.1절).
//
//	PUT    /blobs        주 노드로서 저장 → 201 {"blob_id","group","size","crc32c"}
//	                     X-Objstore-Replicas 가 있으면 그 부 노드들에 같은 id 로 복제한 뒤 응답한다
//	                     X-Objstore-Shards 가 있으면 X-Objstore-Code(k+m, 없으면 4+2)로 인코딩해 그 k+m 노드에
//	                     조각을 흩는다(spec 7.1·6.2절)
//	PUT    /blobs/{id}   부 노드로서 사본 저장(X-Blob-Crc32c 와 대조). 같은 사본이 있으면 그대로 201.
//	                     ?shard=&logical_size= 가 있으면 소거 코드 조각으로 저장
//	GET    /blobs/{id}   조각이면 X-Objstore-Shards·X-Objstore-Code 로 조각을 모아(필요하면 복원해) 원래 바이트를 준다.
//	                     X-Objstore-Raw: 1 이면 이 노드의 조각 바이트 그대로
//	GET    /blobs        그룹의 살아 있는 blob 목록(id 순, ?group=&after=&created_before=unix밀리초&limit=)
//	GET    /blobs/{id}   200 또는 206(Range). 없으면 404
//	HEAD   /blobs/{id}   GET 과 같은 헤더
//	DELETE /blobs/{id}   삭제 표시. 없어도 204
//	POST   /compact      압축 실행(?min_garbage_ratio=, 기본 0.5) — 평소엔 주기 실행
//	POST   /scrub        스크럽 실행(?rate_mb=, 0 이면 제한 없음) — 평소엔 주기 실행
//	GET    /stats        디스크 사용 현황
//	GET    /health       인증 없음
package server

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/ecio"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/suspect"
)

const TokenHeader = "X-Objstore-Token"

type Server struct {
	store      *store.Store
	token      string
	log        *slog.Logger
	replicator *Replicator
	ec         *erasureIO
	suspect    *suspect.Reporter // 닿지 못한 조각 노드를 배치 서비스에 알린다(spec 8.2절). nil 이면 알리지 않는다
}

// Option 은 New 의 선택 설정이다.
type Option func(*Server)

// WithSuspectReporter 는 코디네이터로서 닿지 못한 조각 노드를 배치 서비스에 알리게 한다.
func WithSuspectReporter(r *suspect.Reporter) Option { return func(s *Server) { s.suspect = r } }

// New 는 핸들러를 만든다. token 이 비어 있으면 인증을 하지 않는다(테스트용).
func New(st *store.Store, token string, log *slog.Logger, opts ...Option) http.Handler {
	s := &Server{store: st, token: token, log: log, replicator: NewReplicator(token), ec: newErasureIO()}
	for _, o := range opts {
		o(s)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.health)
	mux.HandleFunc("PUT /blobs", s.auth(s.put))
	mux.HandleFunc("PUT /blobs/{id}", s.auth(s.putReplica))
	mux.HandleFunc("GET /blobs", s.auth(s.list))
	mux.HandleFunc("POST /compact", s.auth(s.compact))
	mux.HandleFunc("GET /stats", s.auth(s.stats))
	mux.HandleFunc("POST /scrub", s.auth(s.scrub))
	mux.HandleFunc("GET /blobs/{id}", s.auth(s.get))
	mux.HandleFunc("HEAD /blobs/{id}", s.auth(s.get))
	mux.HandleFunc("DELETE /blobs/{id}", s.auth(s.delete))
	return mux
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.token != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get(TokenHeader)), []byte(s.token)) != 1 {
			writeError(w, http.StatusUnauthorized, "토큰이 없거나 틀렸다")
			return
		}
		next(w, r)
	}
}

// CorruptHeader 는 "이 노드의 사본(조각)이 손상됐다"는 응답 표시다(500 과 함께). 노드는 살아 있고 다른 사본은 성할 수
// 있으므로, 읽는 쪽은 이 노드를 의심하지 않고 다음 구성원(복제)·다른 조각(소거 코드)으로 넘어간다(spec 2.3·3.5절).
const CorruptHeader = ecio.CorruptHeader

// writeCorrupt 는 손상된 사본이라고 답한다. 본문 code 도 "corrupt" 다.
func writeCorrupt(w http.ResponseWriter) {
	w.Header().Set(CorruptHeader, "1")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusInternalServerError)
	json.NewEncoder(w).Encode(map[string]string{"error": "손상된 blob 이다(체크섬 불일치)", "code": "corrupt"})
}

func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ping(); err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, `{"status":"ok"}`)
}

type putResponse struct {
	BlobID string `json:"blob_id"`
	Group  uint32 `json:"group"`
	Size   int64  `json:"size"`
	CRC32C uint32 `json:"crc32c"`
}

// parseGroup 은 ?group= 을 읽는다. 없으면 1(단일 노드 시절 그룹).
func parseGroup(r *http.Request) (uint32, error) {
	v := r.URL.Query().Get("group")
	if v == "" {
		return 1, nil
	}
	g, err := strconv.ParseUint(v, 10, 32)
	if err != nil || g == 0 {
		return 0, fmt.Errorf("group 은 1 이상의 정수다")
	}
	return uint32(g), nil
}

// requireLength 는 길이를 모르는 본문(chunked)을 거절한다 — 크기를 알아야 볼륨 자리를 정하고 짧은 본문을 잡는다.
func requireLength(w http.ResponseWriter, r *http.Request) bool {
	if r.ContentLength < 0 {
		writeError(w, http.StatusLengthRequired, "Content-Length 가 필요하다")
		return false
	}
	return true
}

func (s *Server) put(w http.ResponseWriter, r *http.Request) {
	group, err := parseGroup(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !requireLength(w, r) {
		return
	}
	// 새 blob 은 내주기 전 통째 검증 상한(VerifyMax) 이하여야 한다 — API 가 본문을 그 이하의 스트라이프로 잘라 보낸다
	// (spec 4.4절). 더 크면 API 설정(OBJSTORE_STRIPE_SIZE)이 잘못된 것이니 받지 않고 드러낸다. 사본·조각 받기(PUT
	// /blobs/{id})는 막지 않는다 — 스트라이프 전에 쓰인 큰 blob 도 복구·옮기기는 돼야 한다.
	if max := s.store.VerifyMax(); r.ContentLength > max {
		s.log.Error("검증 상한보다 큰 새 blob 을 거절한다 — API 스트라이프 크기를 확인할 것", "size", r.ContentLength, "verify_max", max)
		writeError(w, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("새 blob(%d 바이트)은 검증 상한 %d 바이트를 넘을 수 없다 — API 스트라이프 크기를 확인할 것", r.ContentLength, max))
		return
	}
	if shards := r.Header.Get(ShardsHeader); shards != "" {
		s.putErasure(w, r, group, shards)
		return
	}
	info, err := s.store.Put(group, r.Body, r.ContentLength)
	if !s.storeOK(w, err) {
		return
	}
	if replicas := parseReplicas(r.Header.Get(ReplicasHeader)); len(replicas) > 0 {
		if failed, err := s.replicator.replicateAll(r.Context(), s.store, info, replicas); err != nil {
			s.store.Delete(info.ID)
			s.log.Error("복제 실패 — 주 사본을 지웠다", "blob", info.ID.String(), "err", err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			json.NewEncoder(w).Encode(map[string]any{"error": "복제 실패: " + err.Error(), "failed_replicas": failed})
			return
		}
	}
	writeCreated(w, info)
}

func (s *Server) putReplica(w http.ResponseWriter, r *http.Request) {
	id, err := store.ParseBlobID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "blob id 형식이 올바르지 않다")
		return
	}
	group, err := parseGroup(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !requireLength(w, r) {
		return
	}
	var expected *uint32
	if v := r.Header.Get(CRCHeader); v != "" {
		crc, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			writeError(w, http.StatusBadRequest, CRCHeader+" 형식이 올바르지 않다")
			return
		}
		c := uint32(crc)
		expected = &c
	}
	shard, err := parseShard(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	info, err := s.store.PutWithID(group, id, r.Body, r.ContentLength, expected, shard)
	if !s.storeOK(w, err) {
		return
	}
	writeCreated(w, info)
}

// storeOK 는 저장 오류를 HTTP 상태로 바꾼다. 오류가 없으면 true.
func (s *Server) storeOK(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, store.ErrShortBody), errors.Is(err, store.ErrChecksumMismatch):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, err.Error())
	default:
		s.log.Error("blob 저장 실패", "err", err)
		writeError(w, http.StatusInternalServerError, "저장 실패")
	}
	return false
}

func writeCreated(w http.ResponseWriter, info store.BlobInfo) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(putResponse{BlobID: info.ID.String(), Group: info.Group, Size: info.Size, CRC32C: info.CRC32C})
}

func (s *Server) lookup(w http.ResponseWriter, r *http.Request) (*store.Blob, bool) {
	id, err := store.ParseBlobID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "blob 이 없다")
		return nil, false
	}
	b, err := s.store.Get(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "blob 이 없다")
		return nil, false
	}
	if errors.Is(err, store.ErrCorruptBlob) {
		s.log.Warn("손상 표시된 blob 읽기 요청 — 다른 사본에서 읽어야 한다", "blob", id.String())
		writeCorrupt(w)
		return nil, false
	}
	if err != nil {
		s.log.Error("blob 조회 실패", "err", err)
		writeError(w, http.StatusInternalServerError, "조회 실패")
		return nil, false
	}
	return b, true
}

func (s *Server) get(w http.ResponseWriter, r *http.Request) {
	b, ok := s.lookup(w, r)
	if !ok {
		return
	}
	if b.Shard != nil && r.Header.Get(ecio.RawHeader) == "" {
		s.getErasure(w, r, b) // 조각을 모아 원래 blob 으로 — b 는 거기서 닫는다
		return
	}
	defer b.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Accept-Ranges", "bytes")
	h.Set("X-Blob-Crc32c", strconv.FormatUint(uint64(b.CRC32C), 10))
	if b.Shard != nil {
		h.Set(ecio.ShardIndexHeader, strconv.Itoa(b.Shard.Index))
	}

	start, end, partial, err := parseRange(r.Header.Get("Range"), b.Size)
	if err != nil {
		h.Set("Content-Range", fmt.Sprintf("bytes */%d", b.Size))
		writeError(w, http.StatusRequestedRangeNotSatisfiable, err.Error())
		return
	}
	// 작은 blob 은 헤더를 보내기 전에 통째로 검증한다(spec 3.5절). Range 요청이어도 전체를 맞춰 보고 잘라 준다 — 손상이면
	// 바이트를 한 개도 보내지 않고 "손상"으로 답해 읽는 쪽이 다른 사본·조각으로 넘어가게 한다. HEAD 는 본문이 없어 건너뛴다.
	var verified []byte
	if r.Method != http.MethodHead && b.Verifiable() {
		verified, err = b.ReadVerified(start, end)
		if errors.Is(err, store.ErrChecksum) {
			s.log.Error("체크섬 불일치 — 손상 표시하고 거절한다(읽는 쪽은 다른 사본으로)", "blob", b.ID.String(),
				"size", b.Size, "range", fmt.Sprintf("%d-%d", start, end))
			for _, k := range []string{"Accept-Ranges", "X-Blob-Crc32c", ecio.ShardIndexHeader} {
				h.Del(k)
			}
			writeCorrupt(w)
			return
		}
		if err != nil {
			s.log.Error("blob 읽기 실패", "blob", b.ID.String(), "err", err)
			writeError(w, http.StatusInternalServerError, "읽기 실패")
			return
		}
	}
	h.Set("Content-Length", strconv.FormatInt(end-start, 10))
	status := http.StatusOK
	if partial {
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end-1, b.Size))
		status = http.StatusPartialContent
	}
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}

	if verified != nil {
		w.Write(verified)
		return
	}
	// 큰 blob(VerifyMax 초과 — API 스트라이프(spec 4.4절) 전에 쓰인 것뿐이다)은 흘려보내며, 처음부터 끝까지 읽을 때만 끝에서 체크섬을 검증한다(API 는 언제나 Range 로
	// 읽으므로 "전체"는 범위가 blob 전체를 덮는 경우다). 헤더는 이미 나갔으므로 손상이 드러나면 연결을 끊어 클라이언트가
	// 온전한 응답으로 착각하지 않게 한다(Content-Length 만큼 오지 않음). 부분 읽기의 손상은 스크러버(5.4절)가 잡는다.
	var body io.Reader
	if start == 0 && end == b.Size {
		body = b.Verified()
	} else {
		body = b.Range(start, end)
	}
	if _, err := io.Copy(w, body); err != nil {
		if errors.Is(err, store.ErrChecksum) {
			s.log.Error("체크섬 불일치 — 데이터 손상", "blob", b.ID.String())
		}
		panic(http.ErrAbortHandler)
	}
}

type listedBlob struct {
	BlobID      string `json:"blob_id"`
	Size        int64  `json:"size"`
	CRC32C      uint32 `json:"crc32c"`
	CreatedAt   int64  `json:"created_at"`
	Shard       *int   `json:"shard,omitempty"`        // 소거 코드 조각이면 조각 번호(Size 는 조각 크기)
	LogicalSize *int64 `json:"logical_size,omitempty"` // 소거 코드 조각이면 원래 blob 크기
}

type listResponse struct {
	Blobs []listedBlob `json:"blobs"`
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	group, err := parseGroup(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	limit, err := strconv.Atoi(q.Get("limit"))
	if err != nil || limit <= 0 || limit > 1000 {
		limit = 1000
	}
	// 기본은 "지금까지 만든 모두". 생성 시각은 밀리초라 지금과 같은 밀리초에 만든 blob 도 넣으려고 1ms 뒤로 둔다
	// (안 그러면 방금 쓴 blob 이 빠진다 — TestListCompactStats 가 절반쯤 실패했다)
	createdBefore := time.Now().Add(time.Millisecond)
	if v := q.Get("created_before"); v != "" {
		ms, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "created_before 는 unix 밀리초다")
			return
		}
		createdBefore = time.UnixMilli(ms)
	}
	blobs, err := s.store.List(group, q.Get("after"), createdBefore, limit)
	if err != nil {
		s.log.Error("blob 목록 실패", "err", err)
		writeError(w, http.StatusInternalServerError, "목록 실패")
		return
	}
	out := listResponse{Blobs: make([]listedBlob, 0, len(blobs))}
	for _, b := range blobs {
		item := listedBlob{BlobID: b.ID.String(), Size: b.Size, CRC32C: b.CRC32C, CreatedAt: b.CreatedAt.UnixMilli()}
		if b.Shard != nil {
			item.Shard, item.LogicalSize = &b.Shard.Index, &b.Shard.LogicalSize
		}
		out.Blobs = append(out.Blobs, item)
	}
	writeJSON(w, out)
}

func (s *Server) compact(w http.ResponseWriter, r *http.Request) {
	ratio := 0.5
	if v := r.URL.Query().Get("min_garbage_ratio"); v != "" {
		parsed, err := strconv.ParseFloat(v, 64)
		if err != nil || parsed < 0 || parsed > 1 {
			writeError(w, http.StatusBadRequest, "min_garbage_ratio 는 0~1 이다")
			return
		}
		ratio = parsed
	}
	rep, err := s.store.Compact(ratio)
	if err != nil {
		s.log.Error("압축 실패", "err", err)
		writeError(w, http.StatusInternalServerError, "압축 실패")
		return
	}
	writeJSON(w, rep)
}

func (s *Server) scrub(w http.ResponseWriter, r *http.Request) {
	rateMB, err := strconv.ParseInt(r.URL.Query().Get("rate_mb"), 10, 64)
	if err != nil || rateMB < 0 {
		rateMB = 0
	}
	rep, err := s.store.Scrub(rateMB << 20)
	if err != nil {
		s.log.Error("스크럽 실패", "err", err)
		writeError(w, http.StatusInternalServerError, "스크럽 실패")
		return
	}
	s.log.Info("수동 스크럽", "checked", rep.Checked, "bytes", rep.Bytes, "new_corrupt", rep.NewCorrupt,
		"fast_volumes", rep.FastVolumes, "mismatch_volumes", rep.MismatchVolumes, "backfilled_volumes", rep.BackfilledVolumes)
	writeJSON(w, rep)
}

func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	st, err := s.store.Stats()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, st)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (s *Server) delete(w http.ResponseWriter, r *http.Request) {
	id, err := store.ParseBlobID(r.PathValue("id"))
	if err != nil {
		w.WriteHeader(http.StatusNoContent) // 없는 것과 같다
		return
	}
	if err := s.store.Delete(id); err != nil {
		s.log.Error("blob 삭제 실패", "err", err)
		writeError(w, http.StatusInternalServerError, "삭제 실패")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var errBadRange = errors.New("Range 를 만족할 수 없다")

// parseRange 는 단일 범위 "bytes=a-b", "bytes=a-", "bytes=-n" 을 [start,end) 로 바꾼다.
// 헤더가 없거나 해석할 수 없는 형식(여러 범위 등)이면 전체(partial=false)를 준다 — RFC 9110 은
// 이해하지 못한 Range 를 무시하도록 허용한다. 형식은 맞는데 범위를 만족할 수 없으면 errBadRange.
func parseRange(hdr string, size int64) (start, end int64, partial bool, err error) {
	spec, ok := strings.CutPrefix(strings.TrimSpace(hdr), "bytes=")
	if !ok || strings.Contains(spec, ",") {
		return 0, size, false, nil
	}
	a, bStr, ok := strings.Cut(strings.TrimSpace(spec), "-")
	if !ok {
		return 0, size, false, nil
	}
	if a == "" { // 끝에서 n 바이트
		n, perr := strconv.ParseInt(bStr, 10, 64)
		if perr != nil || n < 0 {
			return 0, size, false, nil
		}
		if n == 0 || size == 0 {
			return 0, 0, false, errBadRange
		}
		return max(size-n, 0), size, true, nil
	}
	first, perr := strconv.ParseInt(a, 10, 64)
	if perr != nil || first < 0 {
		return 0, size, false, nil
	}
	last := size - 1
	if bStr != "" {
		l, perr := strconv.ParseInt(bStr, 10, 64)
		if perr != nil || l < first {
			return 0, size, false, nil
		}
		last = min(l, size-1)
	}
	if first >= size {
		return 0, 0, false, errBadRange
	}
	return first, last + 1, true, nil
}
