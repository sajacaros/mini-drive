package store

import (
	"errors"
	"hash/crc32"
	"os"
	"testing"
)

// sealedStore 는 볼륨 하나에 blob 여러 개를 쓰고 봉인한 뒤 봉인 체크섬 계산이 끝나길 기다린다.
func sealedStore(t *testing.T, n int) (*Store, []BlobID, map[BlobID][]byte, uint32) {
	t.Helper()
	s := openT(t, t.TempDir(), Options{WriteVolumes: 1})
	ids, data := putMany(t, s, n)
	vols := s.writeVolumeIDs()
	if err := s.sealVolumes(vols); err != nil {
		t.Fatal(err)
	}
	s.bg.Wait()
	return s, ids, data, vols[0]
}

func fileCRC(t *testing.T, s *Store, vol uint32) uint32 {
	t.Helper()
	b, err := os.ReadFile(volumePath(s.dir, vol))
	if err != nil {
		t.Fatal(err)
	}
	return crc32.Checksum(b, crcTable)
}

func locate(t *testing.T, s *Store, id BlobID) (uint32, int64) {
	t.Helper()
	var vol uint32
	var off int64
	if err := s.db.QueryRow(`SELECT volume_id, offset FROM blobs WHERE blob_id = ?`, id.String()).Scan(&vol, &off); err != nil {
		t.Fatal(err)
	}
	return vol, off
}

// 봉인하면 뒤에서 파일 전체 CRC32C 를 적는다(교재 그림 20).
func TestSealRecordsFileChecksum(t *testing.T) {
	s, _, _, vol := sealedStore(t, 5)
	got, ok, err := s.FileChecksum(vol)
	if err != nil || !ok || got != fileCRC(t, s, vol) {
		t.Fatalf("봉인 체크섬 %d(있음=%v), 파일 %d, %v", got, ok, fileCRC(t, s, vol), err)
	}
}

// 파일 체크섬이 맞으면 needle 마다 보지 않고 한 번에 끝낸다.
func TestScrubSealedVolumeFastPath(t *testing.T) {
	s, _, _, _ := sealedStore(t, 5)
	rep, err := s.Scrub(0)
	if err != nil || rep.FastVolumes != 1 || rep.MismatchVolumes != 0 || rep.BackfilledVolumes != 0 || rep.Checked != 5 ||
		rep.NewCorrupt != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
}

// 파일 체크섬이 다르면 needle 마다 확인해 망가진 blob 을 찾고, 새 기준을 적어 다음 스크럽은 다시 한 번에 끝난다.
func TestScrubSealedVolumeFallsBackToFindBrokenBlob(t *testing.T) {
	s, ids, data, vol := sealedStore(t, 5)
	var hook hookCalls
	s.SetCorruptHook(hook.record)
	victim := ids[3]
	corruptData(t, s, victim, 500)

	rep, err := s.Scrub(0)
	if err != nil || rep.MismatchVolumes != 1 || rep.FastVolumes != 0 || rep.NewCorrupt != 1 || hook.count() != 1 ||
		hook.ids[0] != victim {
		t.Fatalf("%+v %v 훅 %v", rep, err, hook.ids)
	}
	if _, err := s.Get(victim); !errors.Is(err, ErrCorruptBlob) {
		t.Fatalf("망가진 blob 을 못 찾았다: %v", err)
	}
	for _, id := range ids {
		if id != victim && string(readAll(t, s, id)) != string(data[id]) {
			t.Fatal("이웃 blob 이 영향을 받았다")
		}
	}
	if got, _, _ := s.FileChecksum(vol); got != fileCRC(t, s, vol) {
		t.Fatal("새 기준을 적지 않았다")
	}
	again, _ := s.Scrub(0)
	if again.FastVolumes != 1 || again.NewCorrupt != 0 || again.Checked != 4 {
		t.Fatalf("재스크럽 %+v", again)
	}
}

// 지워진 blob 자리(쓰레기)의 손상은 파일 체크섬만 바꾼다 — needle 마다 봐도 살아 있는 blob 은 멀쩡하다.
func TestScrubMismatchInGarbageMarksNothing(t *testing.T) {
	s, ids, _, _ := sealedStore(t, 3)
	vol, off := locate(t, s, ids[1])
	s.Delete(ids[1])
	flipByte(t, s.dir, vol, off+headerSize(formatCurrent)+10)
	rep, err := s.Scrub(0)
	if err != nil || rep.MismatchVolumes != 1 || rep.NewCorrupt != 0 || rep.Checked != 2 {
		t.Fatalf("%+v %v", rep, err)
	}
}

// 이 기능 전에 봉인된 볼륨(체크섬 없음)은 needle 마다 확인한 뒤 체크섬을 채운다.
func TestScrubBackfillsChecksumOfOldSealedVolume(t *testing.T) {
	s, ids, _, vol := sealedStore(t, 4)
	s.db.Exec(`UPDATE volumes SET file_crc32c = NULL WHERE volume_id = ?`, vol)
	corruptData(t, s, ids[0], 1) // 옛 볼륨에 이미 있던 손상 — 채운 기준에 묻히면 안 된다

	rep, err := s.Scrub(0)
	if err != nil || rep.BackfilledVolumes != 1 || rep.NewCorrupt != 1 || rep.Checked != 4 {
		t.Fatalf("%+v %v", rep, err)
	}
	if got, ok, _ := s.FileChecksum(vol); !ok || got != fileCRC(t, s, vol) {
		t.Fatal("체크섬을 채우지 않았다")
	}
	if again, _ := s.Scrub(0); again.FastVolumes != 1 {
		t.Fatalf("채운 뒤 %+v", again)
	}
}

// 쓰기 볼륨으로 열려 있던 동안 생긴 손상은 봉인 때 needle 마다 확인해 잡는다 — 기준에 묻지 않는다.
func TestSealBaselineCatchesCorruptionWhileOpen(t *testing.T) {
	s := openT(t, t.TempDir(), Options{WriteVolumes: 1})
	ids, _ := putMany(t, s, 3)
	corruptData(t, s, ids[2], 7)
	s.sealVolumes(s.writeVolumeIDs())
	s.bg.Wait()
	if _, err := s.Get(ids[2]); !errors.Is(err, ErrCorruptBlob) {
		t.Fatalf("봉인 확인이 손상을 못 잡았다: %v", err)
	}
}

// 압축이 살아 있는 needle 을 옮겨 담은 새 볼륨도 봉인되면 파일 체크섬이 생기고, 옛 볼륨은 사라진다.
func TestCompactedVolumeGetsFileChecksum(t *testing.T) {
	s, ids, data, old := sealedStore(t, 6)
	for _, id := range ids[:4] {
		s.Delete(id)
	}
	if rep, err := s.Compact(0.5); err != nil || rep.Volumes != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	newVol, _ := locate(t, s, ids[4])
	if newVol == old {
		t.Fatal("옮겨지지 않았다")
	}
	s.sealVolumes([]uint32{newVol})
	s.bg.Wait()
	if got, ok, _ := s.FileChecksum(newVol); !ok || got != fileCRC(t, s, newVol) {
		t.Fatal("압축이 쓴 볼륨에 파일 체크섬이 없다")
	}
	if _, ok, err := s.FileChecksum(old); ok || err == nil {
		t.Fatal("옛 볼륨 행이 남았다")
	}
	rep, _ := s.Scrub(0)
	if rep.FastVolumes != 1 || rep.Checked != 2 {
		t.Fatalf("%+v", rep)
	}
	for _, id := range ids[4:] {
		if string(readAll(t, s, id)) != string(data[id]) {
			t.Fatal("옮긴 blob 이 다르다")
		}
	}
}
