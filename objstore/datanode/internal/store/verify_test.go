package store

import (
	"bytes"
	"errors"
	"io"
	"sync"
	"testing"
)

// corruptData 는 blob 데이터 가운데 한 바이트를 뒤집는다.
func corruptData(t *testing.T, s *Store, id BlobID, at int64) {
	t.Helper()
	var vol uint32
	var off int64
	var format int
	if err := s.db.QueryRow(`SELECT volume_id, offset, format FROM blobs WHERE blob_id = ?`, id.String()).
		Scan(&vol, &off, &format); err != nil {
		t.Fatal(err)
	}
	flipByte(t, s.dir, vol, dataOffset(format, off)+at)
}

type hookCalls struct {
	mu  sync.Mutex
	ids []BlobID
}

func (h *hookCalls) record(id BlobID, group uint32) {
	h.mu.Lock()
	h.ids = append(h.ids, id)
	h.mu.Unlock()
}

func (h *hookCalls) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.ids)
}

// 작은 blob 은 Range 요청이어도 전체를 검증한 뒤 잘라 준다 — 손상이면 바이트 없이 ErrChecksum, 손상 표시·훅.
func TestReadVerifiedRejectsCorruptBlobBeforeAnyByte(t *testing.T) {
	s := openT(t, t.TempDir(), Options{})
	var hook hookCalls
	s.SetCorruptHook(hook.record)
	ids, data := putMany(t, s, 3)
	victim := ids[1]

	b, err := s.Get(victim)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := b.ReadVerified(10, 20); err != nil || !bytes.Equal(got, data[victim][10:20]) {
		t.Fatalf("성한 blob 의 범위 %v", err)
	}
	b.Close()

	corruptData(t, s, victim, 900) // 요청 범위(10~20) 밖의 바이트
	b, _ = s.Get(victim)
	got, err := b.ReadVerified(10, 20)
	b.Close()
	if !errors.Is(err, ErrChecksum) || got != nil {
		t.Fatalf("손상된 blob 의 범위를 내준다: %v %d 바이트", err, len(got))
	}
	if _, err := s.Get(victim); !errors.Is(err, ErrCorruptBlob) {
		t.Fatalf("손상 표시가 없다: %v", err)
	}
	if hook.count() != 1 || hook.ids[0] != victim {
		t.Fatalf("훅 %v", hook.ids)
	}
	for _, id := range []BlobID{ids[0], ids[2]} {
		if !bytes.Equal(readAll(t, s, id), data[id]) {
			t.Fatal("이웃 blob 이 영향을 받았다")
		}
	}
}

// 검증 상한보다 큰 blob 은 흘려보내며 끝에서 검증한다 — 마지막 Read 가 ErrChecksum, 손상 표시.
func TestLargeBlobVerifiedWhileStreaming(t *testing.T) {
	s := openT(t, t.TempDir(), Options{VerifyMax: 512})
	var hook hookCalls
	s.SetCorruptHook(hook.record)
	ids, _ := putMany(t, s, 1) // 1000 바이트 > 512
	corruptData(t, s, ids[0], 3)
	b, _ := s.Get(ids[0])
	defer b.Close()
	if b.Verifiable() {
		t.Fatal("상한보다 큰데 통째 검증 대상이다")
	}
	if _, err := b.ReadVerified(0, 10); !errors.Is(err, ErrUnverifiable) {
		t.Fatalf("%v", err)
	}
	if _, err := io.ReadAll(b.Verified()); !errors.Is(err, ErrChecksum) {
		t.Fatalf("흘려보낸 끝에서 손상을 못 잡았다: %v", err)
	}
	if hook.count() != 1 {
		t.Fatal("손상 표시 훅이 불리지 않았다")
	}
}

// 손상 표시된 사본 자리에 성한 사본을 같은 id 로 받으면 바꾼다(수리) — 표시가 지워지고 새 바이트를 내준다.
func TestPutWithIDRepairsCorruptCopy(t *testing.T) {
	s := openT(t, t.TempDir(), Options{})
	ids, data := putMany(t, s, 1)
	id := ids[0]
	corruptData(t, s, id, 0)
	b, _ := s.Get(id)
	b.ReadVerified(0, 1)
	b.Close()
	if _, ok, _ := s.Lookup(id); ok {
		t.Fatal("손상 사본을 가진 것으로 본다(재복제가 건너뛴다)")
	}

	b0 := data[id]
	wrong := uint32(12345)
	if _, err := s.PutWithID(1, id, bytes.NewReader(b0), int64(len(b0)), &wrong, nil); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("기대 CRC 와 다른 사본으로 바꿨다: %v", err)
	}
	info, err := s.PutWithID(1, id, bytes.NewReader(b0), int64(len(b0)), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(readAll(t, s, id), b0) {
		t.Fatal("수리한 사본이 원본과 다르다")
	}
	st, _ := s.Stats()
	if st.CorruptBlobs != 0 || info.ID != id {
		t.Fatalf("수리 뒤 손상 %d", st.CorruptBlobs)
	}
}

// 읽는 사이에 압축이 blob 을 옮겼으면 옛 위치의 손상은 새 위치에 표시하지 않는다.
func TestMarkCorruptIgnoresMovedNeedle(t *testing.T) {
	s := openT(t, t.TempDir(), Options{})
	ids, _ := putMany(t, s, 1)
	var vol uint32
	var off int64
	s.db.QueryRow(`SELECT volume_id, offset FROM blobs WHERE blob_id = ?`, ids[0].String()).Scan(&vol, &off)
	if marked, err := s.markCorrupt(ids[0], 1, vol, off+8); marked || err != nil {
		t.Fatalf("다른 위치인데 표시했다 %v %v", marked, err)
	}
	if marked, err := s.markCorrupt(ids[0], 1, vol, off); !marked || err != nil {
		t.Fatalf("표시하지 못했다 %v %v", marked, err)
	}
	if marked, _ := s.markCorrupt(ids[0], 1, vol, off); marked {
		t.Fatal("이미 표시한 것을 다시 새 손상으로 셌다")
	}
}
