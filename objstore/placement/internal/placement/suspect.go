package placement

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
)

// 의심 보고와 확인 탐침(spec/objstore-design.md 8.2절).
//
// 데이터 경로(API 의 읽기·쓰기, 데이터 노드의 조각 모으기·재복제)가 노드에 닿지 못하면 /suspect 로 알린다. 보고만 믿고
// 표시하면 보고자 쪽 한 방향만 끊긴 경우나 고장 난 보고자가 멀쩡한 노드들을 쓰기에서 빼게 된다. 그래서 배치 서비스가
// 그 노드의 /health 를 직접(짧은 제한으로) 찔러 보고, 자기도 닿지 못할 때만 의심으로 표시한다 — SWIM 의 간접 탐침과
// 같은 발상이다(교재 밖). 같은 노드에 대한 탐침은 동시에 하나만 돌고, 그 사이 들어온 보고는 그 결과를 함께 기다린다.
//
// 탐침은 보고 요청 안에서(동기로) 기다린다. 최대 ProbeTimeout(1초)이고, 보고자는 응답을 기다리지 않는 곳에서
// 보내므로(읽기 응답을 늦추지 않는다) 붙잡혀도 괜찮다. 그 대신 보고자가 응답 뒤에 맵을 다시 받으면 표시가 이미
// 반영되어 있다 — 비동기로 하면 보고자는 언제 다시 받아야 할지 모른다.

// probeCall 은 진행 중인 탐침 하나다. done 이 닫히면 suspected 를 읽어도 된다.
type probeCall struct {
	done      chan struct{}
	suspected bool
}

// Report 는 reporter(보고자 id — 로그용)가 urls 의 노드에 닿지 못했다는 보고를 받는다. 각 노드를 확인해 의심으로
// 표시하고, 의심(또는 이미 다운·의심)인 주소 수를 돌려준다. 모르는 주소는 무시한다. 탐침은 노드마다 동시에 돈다.
func (s *Service) Report(reporter string, urls []string) int {
	results := make([]bool, len(urls))
	var wg sync.WaitGroup
	for i, url := range urls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = s.confirm(reporter, url)
		}()
	}
	wg.Wait()
	n := 0
	for _, ok := range results {
		if ok {
			n++
		}
	}
	return n
}

// confirm 은 보고 하나를 확인한다. 이미 다운·의심이면 탐침 없이 참, 탐침이 진행 중이면 그 결과를 기다린다.
func (s *Service) confirm(reporter, url string) bool {
	url = strings.TrimRight(url, "/")
	s.mu.Lock()
	var n *Node
	for _, c := range s.nodes {
		if strings.TrimRight(c.URL, "/") == url {
			n = c
			break
		}
	}
	if n == nil {
		s.mu.Unlock()
		s.cfg.Log.Info("의심 보고 — 모르는 주소라 무시한다", "reporter", reporter, "url", url)
		return false
	}
	if !s.isUp(n) || s.suspected(n) {
		s.mu.Unlock()
		return true // 이미 알고 있다
	}
	call := s.probes[n.ID]
	joined := call != nil
	if !joined {
		call = &probeCall{done: make(chan struct{})}
		s.probes[n.ID] = call
		go s.probe(n.ID, n.URL, call)
	}
	id := n.ID
	s.mu.Unlock()
	<-call.done
	s.cfg.Log.Info("의심 보고", "reporter", reporter, "node", id, "confirmed", call.suspected, "joined_probe", joined)
	return call.suspected
}

// probe 는 노드의 /health 를 ProbeTimeout 안에 찔러 본다. 닿지 못하면 탐침을 시작한 시각으로 의심을 표시한다 —
// 그 사이 하트비트가 왔다면(LastSeen 이 더 늦다) 살아 있는 것이므로 표시하지 않는 것과 같다(suspected 의 규칙).
func (s *Service) probe(id, url string, call *probeCall) {
	started := s.cfg.Now()
	ctx, cancel := context.WithTimeout(context.Background(), s.cfg.ProbeTimeout)
	err := s.cfg.Probe(ctx, url)
	cancel()

	s.mu.Lock()
	defer func() {
		delete(s.probes, id)
		s.mu.Unlock()
		close(call.done)
	}()
	n := s.nodes[id]
	if n == nil {
		return
	}
	if err == nil {
		s.cfg.Log.Info("의심 보고를 받았지만 배치 서비스는 닿는다 — 의심하지 않는다", "node", id)
		return
	}
	if !started.After(n.LastSeen) {
		s.cfg.Log.Info("탐침은 실패했지만 그 사이 하트비트가 왔다 — 의심하지 않는다", "node", id, "err", err)
		return
	}
	if started.After(n.SuspectedAt) {
		n.SuspectedAt = started
	}
	call.suspected = true
	s.cfg.Log.Warn("배치 서비스도 노드에 닿지 못했다 — 다음 하트비트까지 의심(쓰기에서 빼고 읽기에서 뒤로)", "node", id,
		"err", err)
}

var probeClient = &http.Client{Transport: &http.Transport{
	// 이름 풀이·연결 모두 ctx(ProbeTimeout)가 묶는다. 멈춘 컨테이너의 이름은 바깥 DNS 로 넘어가 느리다.
	DialContext:       (&net.Dialer{}).DialContext,
	DisableKeepAlives: true, // 탐침은 드물다 — 죽은 연결을 재사용해 오판하지 않게
}}

// healthProbe 는 기본 탐침이다: url+"/health" 가 200 이면 닿는다.
func healthProbe(ctx context.Context, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(url, "/")+"/health", nil)
	if err != nil {
		return err
	}
	res, err := probeClient.Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("health %d", res.StatusCode)
	}
	return nil
}
