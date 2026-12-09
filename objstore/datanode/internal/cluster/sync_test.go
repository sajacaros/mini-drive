package cluster

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/server"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, _, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func put(t *testing.T, st *store.Store, group uint32, size int) (store.BlobID, []byte) {
	t.Helper()
	data := make([]byte, size)
	rand.Read(data)
	info, err := st.Put(group, bytes.NewReader(data), int64(size))
	if err != nil {
		t.Fatal(err)
	}
	return info.ID, data
}

func read(t *testing.T, st *store.Store, id store.BlobID) []byte {
	t.Helper()
	b, err := st.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	data, _ := io.ReadAll(b.Verified())
	return data
}

func waitSynced(t *testing.T, s *Syncer, group uint32) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, g := range s.SyncedGroups() {
			if g == group {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("그룹 %d 재복제가 끝나지 않았다", group)
}

func TestSyncPullsOneGroupAndIsIdempotent(t *testing.T) {
	source := openStore(t)
	srv := httptest.NewServer(server.New(source, "secret", slog.New(slog.DiscardHandler)))
	defer srv.Close()
	want := map[store.BlobID][]byte{}
	for i := 0; i < 1200; i++ { // 목록 페이지(500)를 여러 번 넘긴다
		id, data := put(t, source, 3, 200+i%50)
		want[id] = data
	}
	other, _ := put(t, source, 4, 100)
	big, bigData := put(t, source, 3, 9<<20) // 메모리 스풀 한계를 넘는 크기
	want[big] = bigData

	target := openStore(t)
	sy := NewSyncer(target, "secret", slog.New(slog.DiscardHandler))
	sy.Apply(context.Background(), HeartbeatReply{Sync: []SyncInstruction{{Group: 3, Source: srv.URL}}})
	waitSynced(t, sy, 3)
	for id, data := range want {
		if !bytes.Equal(read(t, target, id), data) {
			t.Fatalf("%s 내용이 다르다", id)
		}
	}
	if _, ok, _ := target.Lookup(other); ok {
		t.Fatal("다른 그룹의 blob 까지 가져왔다")
	}

	// 같은 지시가 다시 오면 그대로 둔다. 배치 서비스가 지시를 거두면 작업을 정리한다
	sy.Apply(context.Background(), HeartbeatReply{Sync: []SyncInstruction{{Group: 3, Source: srv.URL}}})
	if g := sy.SyncedGroups(); len(g) != 1 {
		t.Fatalf("%v", g)
	}
	sy.Apply(context.Background(), HeartbeatReply{})
	if g := sy.SyncedGroups(); len(g) != 0 {
		t.Fatalf("지시가 없는데 작업이 남았다 %v", g)
	}

	// 처음부터 다시 돌려도 이미 있는 사본은 건너뛴다(중간에 멈췄다 다시 해도 이어서 채운다)
	sy.Apply(context.Background(), HeartbeatReply{Sync: []SyncInstruction{{Group: 3, Source: srv.URL}}})
	waitSynced(t, sy, 3)
	if st, _ := target.Stats(); st.LiveBlobs != len(want) {
		t.Fatalf("재실행이 사본을 늘렸다 %+v", st)
	}
}

func TestSyncRetriesAfterSourceFailureAndDropsGroups(t *testing.T) {
	source := openStore(t)
	id, data := put(t, source, 5, 1000)
	dead := httptest.NewServer(nil)
	dead.Close() // 닿지 않는 주소

	target := openStore(t)
	sy := NewSyncer(target, "secret", slog.New(slog.DiscardHandler))
	sy.Apply(context.Background(), HeartbeatReply{Sync: []SyncInstruction{{Group: 5, Source: dead.URL}}})
	time.Sleep(200 * time.Millisecond)
	if len(sy.SyncedGroups()) != 0 {
		t.Fatal("출처에 닿지 못했는데 완료라고 한다")
	}

	srv := httptest.NewServer(server.New(source, "secret", slog.New(slog.DiscardHandler)))
	defer srv.Close()
	sy.Apply(context.Background(), HeartbeatReply{Sync: []SyncInstruction{{Group: 5, Source: srv.URL}}})
	waitSynced(t, sy, 5)
	if !bytes.Equal(read(t, target, id), data) {
		t.Fatal("내용이 다르다")
	}

	sy.Apply(context.Background(), HeartbeatReply{DropGroups: []uint32{5}})
	if counts, _ := target.GroupCounts(); counts[5] != 0 {
		t.Fatalf("그룹을 지우지 않았다 %v", counts)
	}
}
