package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/ecio"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
)

// ReplicasHeader 는 주 노드에 보내는 PUT 에 부 노드 주소(쉼표 구분)를 싣는다(spec 6.3절).
const ReplicasHeader = "X-Objstore-Replicas"

// CRCHeader 는 사본 PUT 에 주 노드가 계산한 CRC32C 를 싣는다. 부 노드는 받은 본문과 대조한다.
const CRCHeader = "X-Blob-Crc32c"

// Replicator 는 주 노드가 방금 쓴 blob 을 부 노드에 같은 id 로 복제한다.
type Replicator struct {
	client *http.Client
	token  string
}

func NewReplicator(token string) *Replicator {
	return &Replicator{
		// 큰 blob(5 GiB)도 복제하므로 전체 시간 제한은 두지 않고, 연결·응답 헤더만 묶는다.
		client: &http.Client{Transport: ecio.NewClusterTransport()},
		token:  token,
	}
}

// replicateAll 은 모든 부 노드에 병렬로 복제하고, 하나라도 실패하면 이미 성공한 부 노드의 사본을 지운다.
// 주 노드 사본은 호출자가 지운다 — 모든 사본이 있어야 성공이다(강한 일관성, spec 6.3절).
// 실패하면 실패한 부 노드 주소도 돌려준다 — API 가 배치 서비스에 알려 그 노드가 든 그룹을 쓰기 배정에서 뺀다.
func (rp *Replicator) replicateAll(ctx context.Context, st *store.Store, info store.BlobInfo, replicas []string) ([]string, error) {
	var wg sync.WaitGroup
	errs := make([]error, len(replicas))
	for i, base := range replicas {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = rp.replicate(ctx, st, info, base)
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		var failed []string
		for i, base := range replicas {
			if errs[i] == nil {
				rp.deleteFrom(base, info.ID)
			} else {
				failed = append(failed, base)
			}
		}
		return failed, err
	}
	return nil, nil
}

func (rp *Replicator) replicate(ctx context.Context, st *store.Store, info store.BlobInfo, base string) error {
	b, err := st.Get(info.ID)
	if err != nil {
		return fmt.Errorf("%s: 로컬 사본을 열 수 없다: %w", base, err)
	}
	defer b.Close()
	url := fmt.Sprintf("%s/blobs/%s?group=%d", strings.TrimRight(base, "/"), info.ID, info.Group)
	var body io.Reader = b.Range(0, b.Size)
	if b.Size == 0 {
		// 길이 0 에 본문이 nil 이 아니면 net/http 는 길이를 모르는 것으로 보고 chunked 로 보낸다(사본 노드는 411)
		body = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, body)
	if err != nil {
		return err
	}
	req.ContentLength = b.Size
	req.Header.Set(TokenHeader, rp.token)
	req.Header.Set(CRCHeader, strconv.FormatUint(uint64(info.CRC32C), 10))
	res, err := rp.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", base, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("%s: 복제 실패 %d %s", base, res.StatusCode, msg)
	}
	return nil
}

func (rp *Replicator) deleteFrom(base string, id store.BlobID) {
	req, err := http.NewRequest(http.MethodDelete, strings.TrimRight(base, "/")+"/blobs/"+id.String(), nil)
	if err != nil {
		return
	}
	req.Header.Set(TokenHeader, rp.token)
	if res, err := rp.client.Do(req); err == nil {
		res.Body.Close()
	}
}

// parseReplicas 는 ReplicasHeader 값을 주소 목록으로 바꾼다.
func parseReplicas(header string) []string {
	var out []string
	for _, part := range strings.Split(header, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
