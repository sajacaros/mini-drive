package ecio

import (
	"net"
	"net/http"
	"time"
)

// NewClusterTransport 는 클러스터 안(노드↔노드) HTTP 전송이다. 연결 시간(이름 풀이 포함)을 짧게 묶는다 —
// 멈춘 컨테이너의 이름은 도커 내장 DNS 에 없어 바깥 DNS 로 넘어가 수 초씩 걸리고, 기본 30초 제한이면 조각 하나
// 복원에 수십 초가 든다(E2E 에서 확인: 조각 셋 손실 시 읽기 한 번에 52초). 본문 전송 시간은 묶지 않는다(큰 blob).
func NewClusterTransport() *http.Transport {
	return &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ResponseHeaderTimeout: 5 * time.Minute,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
	}
}
