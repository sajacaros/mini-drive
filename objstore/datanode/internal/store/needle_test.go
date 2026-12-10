package store

import (
	"bytes"
	"database/sql"
	"encoding/binary"
	"hash/crc32"
	"os"
	"testing"
	"time"
)

// 3-5: needle v3 — 조각 정보(번호·원래 크기·부호)를 헤더에 싣는다.

func readHeaderAt(t *testing.T, dir string, volume uint32, off int64) needleHeader {
	t.Helper()
	f, err := os.Open(volumePath(dir, volume))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, maxHeaderSize)
	n, _ := f.ReadAt(buf, off)
	h, err := decodeHeader(buf[:n])
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func location(t *testing.T, s *Store, id BlobID) (vol uint32, off int64, format int) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT volume_id, offset, format FROM blobs WHERE blob_id = ?`, id.String()).
		Scan(&vol, &off, &format); err != nil {
		t.Fatal(err)
	}
	return
}

func TestNeedleV3HeaderRoundTrip(t *testing.T) {
	id := NewBlobID()
	for _, sh := range []*Shard{nil, {Index: 0, LogicalSize: 0, DataShards: 4, ParityShards: 2},
		{Index: 11, LogicalSize: 8<<20 + 5, DataShards: 8, ParityShards: 4}, {Index: 3, LogicalSize: 10}} {
		h, err := decodeHeader(encodeHeader(7, id, 12345, sh))
		if err != nil || h.format != formatV3 || h.group != 7 || h.id != id || h.length != 12345 || !sameShard(h.shard, sh) {
			t.Fatalf("%+v → %+v %v", sh, h, err)
		}
	}
	bad := encodeHeader(7, id, 1, nil)
	bad[32] = 0x80 // 모르는 표시
	if _, err := decodeHeader(bad); err == nil {
		t.Fatal("모르는 표시를 받아들였다")
	}
	if _, err := decodeHeader(bad[:40]); err == nil {
		t.Fatal("짧은 v3 헤더를 받아들였다")
	}
}

func TestPutWritesV3WithShardInfo(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, Options{})
	data := randBytes(t, 3000)
	sh := &Shard{Index: 9, LogicalSize: 24000, DataShards: 8, ParityShards: 4}
	id := NewBlobID()
	if _, err := s.PutWithID(5, id, bytes.NewReader(data), 3000, nil, sh); err != nil {
		t.Fatal(err)
	}
	whole, _ := s.Put(5, bytes.NewReader(data[:100]), 100)

	b, err := s.Get(id)
	if err != nil || !sameShard(b.Shard, sh) || b.format != formatV3 {
		t.Fatalf("%+v %v", b, err)
	}
	b.Close()
	if got := readAll(t, s, id); !bytes.Equal(got, data) {
		t.Fatal("내용이 다르다")
	}
	vol, off, _ := location(t, s, id)
	if h := readHeaderAt(t, dir, vol, off); !sameShard(h.shard, sh) || h.group != 5 {
		t.Fatalf("디스크 헤더 %+v", h)
	}
	vol, off, _ = location(t, s, whole.ID)
	if h := readHeaderAt(t, dir, vol, off); h.shard != nil || h.format != formatV3 {
		t.Fatalf("통째 blob 헤더 %+v", h)
	}
	if _, err := s.PutWithID(5, NewBlobID(), bytes.NewReader(data), 3000, nil, &Shard{Index: 300}); err == nil {
		t.Fatal("한 바이트를 넘는 조각 번호를 받아들였다")
	}
	if rep, _ := s.Scrub(0); rep.NewCorrupt != 0 || rep.Checked != 2 {
		t.Fatalf("스크럽 %+v", rep)
	}
}

// 한 볼륨에 v1·v2·v3 needle 이 섞여 있어도 읽히고, 매핑 재구성도 형식마다 맞게 읽는다.
func TestMixedFormatVolume(t *testing.T) {
	dir := t.TempDir()
	want := writeV1Store(t, dir, 2)   // 볼륨 1: v1 두 개, user_version 0
	s, _, err := Open(dir, Options{}) // 마이그레이션
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	v2id, v2data := appendV2Needle(t, dir, 1, 4)
	want[v2id] = v2data

	s, _, err = Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	fresh := randBytes(t, 777)
	sh := &Shard{Index: 1, LogicalSize: 3000, DataShards: 4, ParityShards: 2}
	v3id := NewBlobID()
	if _, err := s.PutWithID(6, v3id, bytes.NewReader(fresh), 777, nil, sh); err != nil {
		t.Fatal(err)
	}
	want[v3id] = fresh
	if vol, _, _ := location(t, s, v3id); vol != 1 {
		t.Fatalf("v3 needle 이 옛 볼륨 끝에 붙지 않았다(볼륨 %d)", vol)
	}
	for id, data := range want {
		if got := readAll(t, s, id); !bytes.Equal(got, data) {
			t.Fatalf("%s: 섞인 볼륨에서 내용이 다르다", id)
		}
	}
	if rep, err := s.Scrub(0); err != nil || rep.Checked != 4 || rep.NewCorrupt != 0 {
		t.Fatalf("스크럽 %+v %v", rep, err)
	}
	st, _ := s.Stats()
	if vs, _ := s.volumeSize(1); st.LiveBytes != vs {
		t.Fatalf("needleSizeSQL 이 형식별 크기와 다르다: live %d, 볼륨 %d", st.LiveBytes, vs)
	}
	s.Close()

	rep, err := RebuildIndex(dir)
	if err != nil || rep.Blobs != 4 || rep.Shards != 1 || rep.TailBytes != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
	s2 := openT(t, dir, Options{})
	for id, data := range want {
		if got := readAll(t, s2, id); !bytes.Equal(got, data) {
			t.Fatal("재구성 후 내용이 다르다")
		}
	}
	formats := map[BlobID]int{}
	for id := range want {
		_, _, formats[id] = location(t, s2, id)
	}
	if formats[v2id] != formatV2 || formats[v3id] != formatV3 {
		t.Fatalf("형식 %v", formats)
	}
	if b, _ := s2.Get(v2id); b.Group != 4 || b.Shard != nil {
		t.Fatalf("v2 %+v", b)
	}
	if b, _ := s2.Get(v3id); b.Group != 6 || !sameShard(b.Shard, sh) {
		t.Fatalf("v3 %+v", b)
	}
}

// appendV2Needle 은 3-4 까지의 데이터 노드가 쓰던 v2 needle 하나를 볼륨 끝에 붙이고 매핑에 적는다(Store 가 닫혀 있을 때).
func appendV2Needle(t *testing.T, dir string, volume uint32, group uint32) (BlobID, []byte) {
	t.Helper()
	f, err := os.OpenFile(volumePath(dir, volume), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, _ := f.Stat()
	off := st.Size()
	data := randBytes(t, 555)
	id := NewBlobID()
	h := make([]byte, 32)
	binary.BigEndian.PutUint32(h[0:4], magicV2)
	copy(h[4:20], id[:])
	binary.BigEndian.PutUint64(h[20:28], uint64(len(data)))
	binary.BigEndian.PutUint32(h[28:32], group)
	crc := crc32.Checksum(data, crcTable)
	f.WriteAt(h, off)
	f.WriteAt(data, off+32)
	f.WriteAt(encodeFooter(formatV2, crc, int64(len(data))), off+32+int64(len(data)))

	db, err := sql.Open("sqlite", "file:"+dbPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mustExec(t, db, `INSERT INTO blobs(blob_id, group_id, format, volume_id, offset, length, crc32c, created_at)
		VALUES (?,?,?,?,?,?,?,?)`, id.String(), group, formatV2, volume, off, len(data), crc, time.Now().UnixMilli())
	mustExec(t, db, `UPDATE volumes SET size = ? WHERE volume_id = ?`, off+needleSize(formatV2, int64(len(data))), volume)
	return id, data
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

func (s *Store) volumeSize(id uint32) (int64, error) {
	var n int64
	err := s.db.QueryRow(`SELECT size FROM volumes WHERE volume_id = ?`, id).Scan(&n)
	return n, err
}

// putShards 는 부호 k+m 의 조각 하나씩을 count 개 blob 으로 저장한다(노드 하나가 갖는 모양: blob 마다 조각 하나).
func putShards(t *testing.T, s *Store, group uint32, k, m, count int) map[BlobID]*Shard {
	t.Helper()
	out := map[BlobID]*Shard{}
	for i := 0; i < count; i++ {
		logical := int64(1000*k + i)
		size := (logical + int64(k) - 1) / int64(k)
		sh := &Shard{Index: i % (k + m), LogicalSize: logical, DataShards: k, ParityShards: m}
		id := NewBlobID()
		if _, err := s.PutWithID(group, id, bytes.NewReader(randBytes(t, int(size))), size, nil, sh); err != nil {
			t.Fatal(err)
		}
		out[id] = sh
	}
	return out
}

func checkShards(t *testing.T, s *Store, want map[BlobID]*Shard) {
	t.Helper()
	for id, sh := range want {
		meta, ok, err := s.Lookup(id)
		if err != nil || !ok || !sameShard(meta.Shard, sh) {
			t.Fatalf("%s: 조각 정보 %+v, 기대 %+v (%v)", id, meta.Shard, sh, err)
		}
	}
}

// data.db 를 잃어도 v3 needle 에서 조각 번호·원래 크기·부호(4+2·8+4)를 되살린다(3-4 까지의 10.9 한계).
func TestRebuildIndexRestoresShardInfo(t *testing.T) {
	dir := t.TempDir()
	s, _, _ := Open(dir, Options{VolumeMax: 16 << 10})
	want := putShards(t, s, 21, 4, 2, 12)
	for id, sh := range putShards(t, s, 22, 8, 4, 24) {
		want[id] = sh
	}
	whole, _ := s.Put(1, bytes.NewReader(randBytes(t, 100)), 100)
	s.Close()
	os.Remove(dbPath(dir))

	rep, err := RebuildIndex(dir)
	if err != nil || rep.Blobs != 37 || rep.Shards != 36 {
		t.Fatalf("%+v %v", rep, err)
	}
	s2 := openT(t, dir, Options{VolumeMax: 16 << 10})
	checkShards(t, s2, want)
	if meta, ok, _ := s2.Lookup(whole.ID); !ok || meta.Shard != nil {
		t.Fatalf("통째 blob 이 조각으로 되살아났다 %+v", meta)
	}
	listed, _ := s2.List(22, "", time.Now().Add(time.Hour), 1000)
	if len(listed) != 24 {
		t.Fatalf("그룹 22 목록 %d", len(listed))
	}
	for _, b := range listed {
		if b.Shard == nil || b.Shard.DataShards != 8 || b.Shard.ParityShards != 4 {
			t.Fatalf("목록의 조각 정보 %+v", b.Shard)
		}
	}
}

// 압축은 needle 을 통째로 복사하므로 v3 헤더(조각 정보)가 그대로 옮겨지고, 그 뒤 매핑을 잃어도 되살아난다.
func TestCompactionKeepsV3ShardHeader(t *testing.T) {
	dir := t.TempDir()
	s, _, _ := Open(dir, Options{VolumeMax: 8 << 10})
	want := putShards(t, s, 31, 8, 4, 40)
	i := 0
	for id := range want {
		if i%2 == 0 {
			s.Delete(id)
			delete(want, id)
		}
		i++
	}
	rep, err := s.Compact(0.3)
	if err != nil || rep.Volumes == 0 || rep.MovedBlobs == 0 {
		t.Fatalf("%+v %v", rep, err)
	}
	checkShards(t, s, want)
	for id, sh := range want {
		vol, off, format := location(t, s, id)
		if h := readHeaderAt(t, dir, vol, off); format != formatV3 || h.id != id || !sameShard(h.shard, sh) {
			t.Fatalf("옮긴 needle 헤더 %+v (형식 %d)", h, format)
		}
	}
	if sr, _ := s.Scrub(0); sr.NewCorrupt != 0 || sr.Checked != len(want) {
		t.Fatalf("스크럽 %+v", sr)
	}
	s.Close()
	os.Remove(dbPath(dir))
	if _, err := RebuildIndex(dir); err != nil {
		t.Fatal(err)
	}
	s2 := openT(t, dir, Options{VolumeMax: 8 << 10})
	checkShards(t, s2, want)
}

// 부호를 싣지 않은 조각(옛 주 노드)은 부호 모름(0)으로 저장된다. 마이그레이션 뒤 3-4 까지의 조각 행도 같다(NULL).
func TestShardWithoutCodeIsUnknown(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, Options{})
	id := NewBlobID()
	s.PutWithID(3, id, bytes.NewReader([]byte("abc")), 3, nil, &Shard{Index: 2, LogicalSize: 10})
	if meta, _, _ := s.Lookup(id); meta.Shard == nil || meta.Shard.DataShards != 0 || meta.Shard.ParityShards != 0 {
		t.Fatalf("부호 없는 조각 %+v", meta.Shard)
	}
	var version int
	s.db.QueryRow(`PRAGMA user_version`).Scan(&version)
	if version != len(migrations) {
		t.Fatalf("user_version %d", version)
	}
}
