package ecio

import (
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/erasure"
)

// CodeHeader 는 소거 코드 그룹의 부호 "k+m"(예: 8+4)이다(spec 10.11절). API 가 클러스터 맵에서 그룹의 부호를 읽어
// 조각 목록(X-Objstore-Shards)과 함께 싣는다. 노드는 조각 수로 부호를 짐작하지 않는다 — 6조각이 4+2 일 수도 3+3 일 수도 있다.
// 없으면 3-3 의 유일한 부호였던 4+2 로 본다(하위 호환).
const CodeHeader = "X-Objstore-Code"

// DefaultK, DefaultM 은 부호를 적지 않은 요청·지시의 부호다.
const (
	DefaultK = 4
	DefaultM = 2
)

// maxShards 는 받아들이는 조각 수의 상한이다. 그룹 하나가 노드 k+m 개라 실제로는 훨씬 작다.
const maxShards = 32

var (
	codecMu sync.Mutex
	codecs  = map[[2]int]*erasure.Codec{}
)

// CodecFor 는 k+m 부호를 돌려준다(만든 부호는 다시 쓴다). k, m 이 0 이면 기본 부호(4+2).
func CodecFor(k, m int) (*erasure.Codec, error) {
	if k == 0 && m == 0 {
		k, m = DefaultK, DefaultM
	}
	if k < 1 || m < 1 || k+m > maxShards {
		return nil, fmt.Errorf("부호 %d+%d 는 쓸 수 없다", k, m)
	}
	codecMu.Lock()
	defer codecMu.Unlock()
	if c := codecs[[2]int{k, m}]; c != nil {
		return c, nil
	}
	c, err := erasure.New(k, m)
	if err != nil {
		return nil, err
	}
	codecs[[2]int{k, m}] = c
	return c, nil
}

// ParseCode 는 CodeHeader 값 "k+m" 의 부호를 돌려준다. 비어 있으면 기본 부호(4+2).
func ParseCode(header string) (*erasure.Codec, error) {
	header = strings.TrimSpace(header)
	if header == "" {
		return CodecFor(DefaultK, DefaultM)
	}
	ks, ms, ok := strings.Cut(header, "+")
	k, err1 := strconv.Atoi(strings.TrimSpace(ks))
	m, err2 := strconv.Atoi(strings.TrimSpace(ms))
	if !ok || err1 != nil || err2 != nil || k < 1 || m < 1 {
		return nil, fmt.Errorf("%s %q 가 올바르지 않다(k+m)", CodeHeader, header)
	}
	return CodecFor(k, m)
}

// FormatCode 는 부호를 CodeHeader 값으로 쓴다.
func FormatCode(c *erasure.Codec) string {
	return fmt.Sprintf("%d+%d", c.DataShards(), c.ParityShards())
}
