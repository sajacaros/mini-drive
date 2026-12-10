// Package suspect 는 데이터 노드가 닿지 못한 다른 노드를 배치 서비스에 알리는 일이다(spec/objstore-design.md 8.2절).
//
// 코디네이터로서 조각을 모으다, 또는 재복제·옮기기에서 출처에 닿지 못하면 그 노드 주소를 POST /suspect 로 보낸다.
// 배치 서비스는 직접 확인한 뒤 의심으로 표시하고, 클러스터 맵을 받는 API 는 그 노드를 읽기에서 뒤로 미룬다 —
// 다운 판정(하트비트 15초)을 기다리지 않고 다음 요청부터 그 노드에 연결 제한(2초)을 쓰지 않게.
//
// 보고는 비동기·최선 노력이다: 부르는 쪽(읽기 응답)을 붙잡지 않고, 배치 서비스가 죽어 있어도 실패는 로그만 남긴다.
// 같은 대상은 Cooldown(기본 5초)에 한 번만 보낸다 — 장애 중 요청마다 보고가 쏟아지지 않게.
package suspect

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

// DefaultCooldown 은 같은 대상에 대한 보고 간격이다.
const DefaultCooldown = 5 * time.Second

// Reporter 는 의심 보고자다. nil 이면 아무것도 하지 않는다(배치 서비스 없는 단일 노드·테스트).
type Reporter struct {
	id        string
	placement string
	token     string
	client    *http.Client
	log       *slog.Logger
	cooldown  time.Duration
	now       func() time.Time

	mu       sync.Mutex
	last     map[string]time.Time // 대상 → 마지막으로 보낸 시각
	inflight sync.WaitGroup
}

// New 는 reporterID(이 노드의 id — 배치 서비스가 로그에 남긴다)로 placementURL 에 보고하는 보고자를 만든다.
func New(reporterID, placementURL, token string, log *slog.Logger) *Reporter {
	return &Reporter{id: reporterID, placement: strings.TrimRight(placementURL, "/"), token: token,
		// 배치 서비스는 확인 탐침(최대 1초)을 하고 답한다
		client: &http.Client{Timeout: 5 * time.Second}, log: log, cooldown: DefaultCooldown, now: time.Now,
		last: map[string]time.Time{}}
}

// Report 는 url 의 노드에 닿지 못했다고 알린다. why 는 로그용(무엇을 하다 닿지 못했나). 바로 돌아온다.
func (r *Reporter) Report(url, why string) {
	if r == nil || url == "" {
		return
	}
	url = strings.TrimRight(url, "/")
	now := r.now()
	r.mu.Lock()
	if t, ok := r.last[url]; ok && now.Sub(t) < r.cooldown {
		r.mu.Unlock()
		return
	}
	r.last[url] = now
	for u, t := range r.last { // 오래된 기록은 버린다(대상 수가 작아 훑어도 싸다)
		if now.Sub(t) >= r.cooldown {
			delete(r.last, u)
		}
	}
	r.inflight.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.inflight.Done()
		confirmed, err := r.send(url)
		if err != nil {
			r.log.Warn("의심 보고 실패(무시한다)", "node", url, "why", why, "err", err)
			return
		}
		r.log.Info("닿지 못한 노드를 배치 서비스에 알렸다", "node", url, "why", why, "confirmed", confirmed)
	}()
}

// Wait 는 보내는 중인 보고가 끝날 때까지 기다린다(테스트·종료용).
func (r *Reporter) Wait() {
	if r != nil {
		r.inflight.Wait()
	}
}

func (r *Reporter) send(url string) (bool, error) {
	body, _ := json.Marshal(map[string]any{"urls": []string{url}, "reporter": r.id})
	req, err := http.NewRequest(http.MethodPost, r.placement+"/suspect", bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Objstore-Token", r.token)
	res, err := r.client.Do(req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return false, fmt.Errorf("배치 서비스 응답 %d", res.StatusCode)
	}
	var out struct {
		Suspected int `json:"suspected"`
	}
	json.NewDecoder(res.Body).Decode(&out)
	return out.Suspected > 0, nil
}
