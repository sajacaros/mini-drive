package store

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound  = errors.New("blob 이 없다")
	ErrShortBody = errors.New("본문이 선언한 길이보다 짧다")
	ErrTooLarge  = errors.New("blob 이 허용 크기를 넘는다")
	ErrChecksum  = errors.New("blob 체크섬이 맞지 않는다(데이터 손상)")
	// ErrChecksumMismatch 는 복제·복구로 받은 사본이 주 노드가 알려 준 CRC 와 다를 때다(전송 중 손상).
	ErrChecksumMismatch = errors.New("받은 사본의 체크섬이 기대값과 다르다")
	// ErrConflict 는 같은 id 의 다른 내용 사본이 이미 있을 때다.
	ErrConflict = errors.New("같은 id 의 다른 blob 이 있다")
	ErrCorrupt  = errors.New("볼륨 파일이 매핑보다 짧다(데이터 손실)")
	// ErrCorruptBlob 은 스크러버가 손상을 확인한 blob 이다. 잘못된 바이트를 내주지 않으려고 읽기를 거절한다.
	ErrCorruptBlob = errors.New("손상된 blob 이다(스크러버가 체크섬 불일치를 확인)")
)

// Options 는 저장 엔진 설정이다. 0 값은 기본값을 쓴다.
type Options struct {
	// VolumeMax 를 넘으면 볼륨을 봉인하고 새 볼륨을 연다(교재의 "수 GB 에서 봉인"). 기본 1 GiB.
	VolumeMax int64
	// MaxBlob 은 blob 하나의 상한. S3 의 PutObject·UploadPart 상한과 같은 5 GiB 가 기본.
	MaxBlob int64
	// MemSpool 이하 크기의 본문은 임시 파일 대신 메모리에 받는다. 기본 8 MiB.
	MemSpool int64
	// WriteVolumes 는 동시에 열어 두는 쓰기 볼륨 수(spec 3.2절). 기본: GOMAXPROCS ≤ 2 면 그 수, 아니면 ⌈log2 GOMAXPROCS⌉.
	WriteVolumes int
	// SealSlack 보다 남은 공간이 적은 쓰기 볼륨은 "거의 찼다" — 다른 needle 에 자리가 필요할 때 봉인한다.
	// 그 전까지는 들어가는 작은 needle 로 채운다. 기본 16 MiB(Mini Drive 파트 8 MiB 의 두 배), VolumeMax/4 이하.
	SealSlack int64
	// VerifyMax 이하의 blob 은 읽을 때 통째로 메모리에 읽어 CRC 를 확인한 뒤에 내준다(spec 3.5절). 기본 16 MiB.
	// API 는 본문을 이 이하의 스트라이프(기본 8 MiB, spec 4.4절)로 잘라 쓰고, 서버는 이보다 큰 새 blob 을 413 으로
	// 거절한다 — 그래서 새 blob 은 모두 이 검증을 받는다. API 의 StripePolicy.DATANODE_VERIFY_MAX 와 같은 값이어야 한다.
	// 소거 코드 조각은 그 1/k 라 훨씬 작다.
	VerifyMax int64
	// SealChecksumRate 는 봉인할 때 볼륨 파일 체크섬을 계산하는 읽기의 초당 바이트 상한이다(0 이면 제한 없음, spec 5.4절).
	SealChecksumRate int64
}

func (o *Options) fill() {
	if o.VolumeMax <= 0 {
		o.VolumeMax = 1 << 30
	}
	if o.MaxBlob <= 0 {
		o.MaxBlob = 5 << 30
	}
	if o.MemSpool <= 0 {
		o.MemSpool = 8 << 20
	}
	if o.WriteVolumes <= 0 {
		o.WriteVolumes = defaultWriteVolumes(runtime.GOMAXPROCS(0))
	}
	if o.SealSlack <= 0 {
		o.SealSlack = min(16<<20, o.VolumeMax/4)
	}
	if o.VerifyMax <= 0 {
		o.VerifyMax = 16 << 20
	}
}

// BlobInfo 는 저장된 blob 의 요약이다. PUT 응답으로 그대로 나간다.
type BlobInfo struct {
	ID     BlobID
	Group  uint32
	Shard  *Shard // 소거 코드 조각이면 있다
	Size   int64
	CRC32C uint32
}

// OpenReport 는 Open 이 기동 중 바로잡은 것을 알려 준다(로그용).
type OpenReport struct {
	// Truncated 는 쓰다 만 꼬리를 잘라 낸 쓰기 볼륨과 잘라 낸 바이트다(쓰기 볼륨이 여러 개라 여럿일 수 있다).
	Truncated      map[uint32]int64
	TruncatedBytes int64
	WriteVolumes   int // 기동 뒤 열린 쓰기 볼륨 수
}

// Store 는 데이터 노드 하나의 저장 엔진이다. 메서드는 여러 고루틴에서 동시에 불러도 된다.
type Store struct {
	dir  string
	opts Options
	db   *sql.DB

	// pool 은 쓰기 볼륨 N개다(writers.go). 쓰기는 볼륨 하나를 잡고 "이어 붙이기 + fsync" 를 한다 — 한 볼륨 안에서는
	// needle 이 차례로 붙어야 하므로 직렬이고(교재: 쓰기는 직렬), 볼륨끼리는 동시에 쓴다(교재: 코어마다 쓰기 파일).
	// 본문은 잠금 밖에서 먼저 받아 둔다.
	pool writePool
	// dbw 는 data.db 쓰기 트랜잭션을 직렬화한다. SQLite 는 작성자가 하나라 어차피 직렬인데, 엔진의 바쁨 대기
	// (busy_timeout, 점점 길게 자며 재시도)보다 Go 잠금이 넘겨주기가 빠르다.
	dbw sync.Mutex

	// handles 는 볼륨별 읽기용 파일 핸들(참조 수 포함). ReadAt 은 동시 호출에 안전하다.
	handles *volumeHandles

	// compactMu 는 압축이 한 번에 하나만 돌게 한다(주기 실행과 수동 실행이 겹치지 않게).
	compactMu sync.Mutex

	// onCorrupt 는 needle 에 손상 표시를 새로 적을 때 부른다(verify.go). 성한 사본으로 고치는 일을 깨운다.
	hookMu    sync.Mutex
	onCorrupt func(id BlobID, group uint32)

	// bg 는 봉인 체크섬 같은 뒤쪽 작업이다. Close 는 closing 을 닫아 멈추게 하고 끝나길 기다린다.
	bgMu     sync.Mutex
	bgClosed bool
	bg       sync.WaitGroup
	closing  chan struct{}
}

func volumePath(dir string, id uint32) string {
	return filepath.Join(dir, "volumes", fmt.Sprintf("%08d.dat", id))
}

func dbPath(dir string) string { return filepath.Join(dir, "data.db") }

func openDB(path string) (*sql.DB, error) {
	dsn := "file:" + path +
		"?_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	const schema = `
CREATE TABLE IF NOT EXISTS volumes (
  volume_id INTEGER PRIMARY KEY,
  size      INTEGER NOT NULL,          -- 매핑에 커밋된 needle 들의 끝. 파일이 이보다 길면 꼬리는 쓰다 만 것이다.
  sealed    INTEGER NOT NULL DEFAULT 0
);
-- 교재 표 3·4 의 object_mapping. 이름은 blob 으로 바꿨다(데이터 노드는 객체를 모른다).
CREATE TABLE IF NOT EXISTS blobs (
  blob_id    TEXT PRIMARY KEY,
  volume_id  INTEGER NOT NULL,
  offset     INTEGER NOT NULL,          -- needle 시작 위치
  length     INTEGER NOT NULL,          -- 데이터 바이트 수
  crc32c     INTEGER NOT NULL,
  created_at INTEGER NOT NULL,
  deleted_at INTEGER                    -- 삭제 표시. 공간 회수는 2차 GC 가 한다.
);
CREATE INDEX IF NOT EXISTS blobs_volume ON blobs(volume_id);`
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("data.db 스키마: %w", err)
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("data.db 마이그레이션: %w", err)
	}
	return db, nil
}

// migrations 는 PRAGMA user_version 순서대로 한 번씩 적용한다. 이미 운영 중인 data.db 도 기동하면서 따라온다.
var migrations = []string{
	// 1: 스크러버가 체크섬 불일치를 발견한 시각. 손상된 blob 은 내주지 않는다(spec 5.4절).
	`ALTER TABLE blobs ADD COLUMN corrupt_at INTEGER`,
	// 2·3: 복제 그룹(spec 6.1절)과 needle 형식. 그 전 데이터는 그룹 1·형식 v1 이다.
	`ALTER TABLE blobs ADD COLUMN group_id INTEGER NOT NULL DEFAULT 1`,
	`ALTER TABLE blobs ADD COLUMN format INTEGER NOT NULL DEFAULT 1`,
	// 4: 그룹별 목록(쓰레기 수집·복구)
	`CREATE INDEX IF NOT EXISTS blobs_group ON blobs(group_id, blob_id)`,
	// 5·6: 소거 코드 조각(spec 7.1절). 조각이면 조각 번호와 원래 blob 크기, 통째 blob 이면 NULL
	`ALTER TABLE blobs ADD COLUMN shard_index INTEGER`,
	`ALTER TABLE blobs ADD COLUMN logical_size INTEGER`,
	// 7·8: 조각의 부호 k+m(spec 3.4절). 3-4 부터 그룹마다 부호가 달라 노드가 조각 번호만으로는 부호를 알 수 없다.
	// 이미 있는 조각 행은 NULL(모름)로 둔다 — 3-4 이후 데이터에는 8+4 조각도 있어 4+2 로 채우면 틀린 값이 된다.
	// 부호는 그룹(배치 서비스)이 원본이고, 노드가 읽고 재구성할 때도 요청·지시의 부호를 쓴다. 이 열은 매핑을 잃었을 때
	// 되살릴 정보와 진단용이다.
	`ALTER TABLE blobs ADD COLUMN data_shards INTEGER`,
	`ALTER TABLE blobs ADD COLUMN parity_shards INTEGER`,
	// 9: 봉인 볼륨의 파일 전체 CRC32C(교재 그림 20, spec 5.4절). 봉인할 때 뒤에서 계산해 적고, 스크러버는 이것이 맞으면
	// needle 마다 보지 않는다. NULL 이면 모름 — 이 마이그레이션 전에 봉인된 볼륨은 스크러버가 needle 마다 확인한 뒤 채운다.
	`ALTER TABLE volumes ADD COLUMN file_crc32c INTEGER`,
}

// Shard 는 소거 코드 조각의 정체다: 몇 번째 조각이고 원래 blob 이 몇 바이트인지, 그룹의 부호(k+m)가 무엇인지.
// DataShards·ParityShards 가 0 이면 부호를 모른다(3-5 전에 쓴 조각, 부호를 싣지 않은 주 노드가 보낸 조각).
type Shard struct {
	Index        int
	LogicalSize  int64
	DataShards   int
	ParityShards int
}

// shardSelect 는 shardFrom 이 읽는 열이다.
const shardSelect = `shard_index, logical_size, data_shards, parity_shards`

func shardColumns(sh *Shard) (index, logical, k, m any) {
	if sh == nil {
		return nil, nil, nil, nil
	}
	index, logical = sh.Index, sh.LogicalSize
	if sh.DataShards > 0 || sh.ParityShards > 0 {
		k, m = sh.DataShards, sh.ParityShards
	}
	return index, logical, k, m
}

// shardCols 는 shardSelect 를 Scan 할 자리다.
type shardCols struct{ index, logical, k, m sql.NullInt64 }

func (c *shardCols) dest() []any { return []any{&c.index, &c.logical, &c.k, &c.m} }

func (c *shardCols) shard() *Shard {
	if !c.index.Valid {
		return nil
	}
	return &Shard{Index: int(c.index.Int64), LogicalSize: c.logical.Int64, DataShards: int(c.k.Int64),
		ParityShards: int(c.m.Int64)}
}

func migrate(db *sql.DB) error {
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	for i := version; i < len(migrations); i++ {
		if _, err := db.Exec(migrations[i]); err != nil {
			return fmt.Errorf("%d번: %w", i+1, err)
		}
		if _, err := db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			return err
		}
	}
	return nil
}

// Open 은 dir 의 저장 엔진을 연다. 없으면 만든다. 쓰다 만 볼륨 꼬리는 잘라 낸다.
func Open(dir string, opts Options) (*Store, OpenReport, error) {
	opts.fill()
	var rep OpenReport
	for _, sub := range []string{"volumes", "tmp"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			return nil, rep, err
		}
	}
	// 지난 실행이 남긴 스풀 파일은 아무도 쓰지 않는다.
	if ents, err := os.ReadDir(filepath.Join(dir, "tmp")); err == nil {
		for _, e := range ents {
			os.Remove(filepath.Join(dir, "tmp", e.Name()))
		}
	}
	db, err := openDB(dbPath(dir))
	if err != nil {
		return nil, rep, err
	}
	s := &Store{dir: dir, opts: opts, db: db, handles: newVolumeHandles(dir), closing: make(chan struct{})}
	if err := s.openWriteVolumes(&rep); err != nil {
		s.Close()
		return nil, rep, err
	}
	rep.WriteVolumes = len(s.pool.vols)
	if err := s.removeOrphanVolumeFiles(); err != nil {
		s.Close()
		return nil, rep, err
	}
	return s, rep, nil
}

// removeOrphanVolumeFiles 는 매핑에 없는 볼륨 파일을 지운다. 압축이 볼륨 행을 지운 뒤 파일을 지우기
// 전에 죽었을 때 남는다. 새 볼륨은 행을 먼저 커밋하고 파일을 만들므로 행 없는 파일은 이것뿐이다.
// 볼륨 번호는 단조 증가라(writePool.nextID) 지운 번호를 다시 쓰지 않는다.
func (s *Store) removeOrphanVolumeFiles() error {
	ids, err := listVolumes(s.dir)
	if err != nil {
		return err
	}
	for _, id := range ids {
		var exists int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM volumes WHERE volume_id = ?`, id).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			if err := removeIfExists(volumePath(s.dir, id)); err != nil {
				return err
			}
		}
	}
	return nil
}

// Close 는 모든 파일과 DB 를 닫는다.
// 진행 중인 쓰기는 끝까지 기다린다.
func (s *Store) Close() error {
	var errs []error
	errs = append(errs, s.closePool())
	s.bgMu.Lock()
	if !s.bgClosed {
		s.bgClosed = true
		close(s.closing)
	}
	s.bgMu.Unlock()
	s.bg.Wait()
	errs = append(errs, s.handles.closeAll())
	errs = append(errs, s.db.Close())
	return errors.Join(errs...)
}

// background 는 fn 을 뒤에서 돌린다. 닫히는 중이면 돌리지 않는다(Close 가 끝나길 기다린다).
// 실패는 무시한다 — 봉인 체크섬은 스크러버가 다시 채운다.
func (s *Store) background(fn func()) {
	s.bgMu.Lock()
	defer s.bgMu.Unlock()
	if s.bgClosed {
		return
	}
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		fn()
	}()
}

func (s *Store) isClosing() bool {
	select {
	case <-s.closing:
		return true
	default:
		return false
	}
}

// Ping 은 헬스체크용이다.
func (s *Store) Ping() error { return s.db.Ping() }

// spool 은 잠금 밖에서 본문을 받아 두는 곳이다. 받으면서 CRC 를 계산한다.
type spool struct {
	mem  []byte
	file *os.File
}

func (sp *spool) reader() io.Reader {
	if sp.file != nil {
		return io.NewSectionReader(sp.file, 0, 1<<62)
	}
	return bytes.NewReader(sp.mem)
}

func (sp *spool) close() {
	if sp.file != nil {
		name := sp.file.Name()
		sp.file.Close()
		os.Remove(name)
	}
}

func (s *Store) receive(r io.Reader, size int64) (*spool, uint32, error) {
	h := crc32.New(crcTable)
	if size <= s.opts.MemSpool {
		buf := make([]byte, size)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, 0, fmt.Errorf("%w: %v", ErrShortBody, err)
		}
		h.Write(buf)
		return &spool{mem: buf}, h.Sum32(), nil
	}
	f, err := os.CreateTemp(filepath.Join(s.dir, "tmp"), "spool-*")
	if err != nil {
		return nil, 0, err
	}
	sp := &spool{file: f}
	n, err := io.CopyN(io.MultiWriter(f, h), r, size)
	if err != nil || n != size {
		sp.close()
		return nil, 0, fmt.Errorf("%w: %d/%d 바이트에서 %v", ErrShortBody, n, size, err)
	}
	return sp, h.Sum32(), nil
}

// Spooled 는 잠금 밖에서 받아 둔 본문이다. 아무 위치나 읽을 수 있다 — 소거 코드 주 노드가 blob 의 네 구간을
// 동시에 읽어 패리티를 만들 때 쓴다. 다 쓰면 Close 한다.
type Spooled struct {
	sp  *spool
	CRC uint32
}

func (s *Spooled) ReadAt(p []byte, off int64) (int, error) {
	if s.sp.file != nil {
		return s.sp.file.ReadAt(p, off)
	}
	return bytes.NewReader(s.sp.mem).ReadAt(p, off)
}

func (s *Spooled) Close() { s.sp.close() }

// Spool 은 r 에서 정확히 size 바이트를 받아 둔다(작으면 메모리, 크면 임시 파일).
func (s *Store) Spool(r io.Reader, size int64) (*Spooled, error) {
	if size < 0 || size > s.opts.MaxBlob {
		return nil, ErrTooLarge
	}
	sp, crc, err := s.receive(r, size)
	if err != nil {
		return nil, err
	}
	return &Spooled{sp: sp, CRC: crc}, nil
}

// Put 은 r 에서 정확히 size 바이트를 읽어 그룹 group 의 새 blob 으로 저장한다(id 는 여기서 만든다).
// 반환되면 데이터는 fsync 됐고 매핑도 커밋됐다.
func (s *Store) Put(group uint32, r io.Reader, size int64) (BlobInfo, error) {
	return s.put(group, NewBlobID(), r, size, nil, nil)
}

// PutWithID 는 주 노드가 정한 id 로 사본을 저장한다(복제·복구). expectedCRC 가 있으면 받은 본문과 대조한다.
// 같은 내용의 사본이 이미 있으면 그대로 성공한다 — 복제 재시도가 안전하다.
// shard 가 있으면 소거 코드 조각으로 저장한다.
func (s *Store) PutWithID(group uint32, id BlobID, r io.Reader, size int64, expectedCRC *uint32, shard *Shard) (BlobInfo, error) {
	var length int64
	var crc uint32
	// 손상 표시된 사본은 없는 것으로 친다 — 성한 사본을 받아 그 자리를 바꾸는 것이 곧 수리다(INSERT OR REPLACE 가
	// corrupt_at 을 지운 새 행을 쓰고, 옛 needle 은 쓰레기로 남아 압축이 회수한다).
	err := s.db.QueryRow(`SELECT length, crc32c FROM blobs WHERE blob_id = ? AND deleted_at IS NULL AND corrupt_at IS NULL`,
		id.String()).Scan(&length, &crc)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return s.put(group, id, r, size, expectedCRC, shard)
	case err != nil:
		return BlobInfo{}, err
	}
	// 이미 있다. 기대 CRC 가 없으면 받은 본문의 CRC 를 계산해 대조한다(길이만 같은 다른 내용을 걸러 낸다).
	incoming := expectedCRC
	if incoming == nil {
		h := crc32.New(crcTable)
		if n, err := io.CopyN(h, r, size); err != nil || n != size {
			return BlobInfo{}, fmt.Errorf("%w: %d/%d 바이트", ErrShortBody, n, size)
		}
		c := h.Sum32()
		incoming = &c
	} else {
		io.Copy(io.Discard, io.LimitReader(r, size))
	}
	if length != size || *incoming != crc {
		return BlobInfo{}, fmt.Errorf("%w: %s 가 다른 내용으로 이미 있다", ErrConflict, id)
	}
	return BlobInfo{ID: id, Group: group, Size: size, CRC32C: crc, Shard: shard}, nil
}

func (s *Store) put(group uint32, id BlobID, r io.Reader, size int64, expectedCRC *uint32, shard *Shard) (BlobInfo, error) {
	if size < 0 || size > s.opts.MaxBlob {
		return BlobInfo{}, ErrTooLarge
	}
	if !validShard(shard) {
		return BlobInfo{}, fmt.Errorf("조각 정보가 올바르지 않다: %+v", *shard)
	}
	sp, crc, err := s.receive(r, size)
	if err != nil {
		return BlobInfo{}, err
	}
	defer sp.close()
	if expectedCRC != nil && *expectedCRC != crc {
		return BlobInfo{}, fmt.Errorf("%w: 기대 %d, 받은 %d", ErrChecksumMismatch, *expectedCRC, crc)
	}

	n := needleSize(formatCurrent, size)
	v, err := s.acquireVolume(n)
	if err != nil {
		return BlobInfo{}, err
	}
	off := v.size // 잡은 동안 v.size 는 바뀌지 않는다
	committed := off
	defer func() { s.releaseVolume(v, committed) }()
	if err := s.appendNeedle(v.f, off, group, id, size, crc, shard, sp.reader()); err != nil {
		v.f.Truncate(off) // 쓰다 만 꼬리를 되돌린다. 실패해도 다음 기동 때 잘린다.
		return BlobInfo{}, err
	}
	if err := s.commitPut(v.id, off, n, group, id, size, crc, shard); err != nil {
		v.f.Truncate(off)
		return BlobInfo{}, err
	}
	committed = off + n
	return BlobInfo{ID: id, Group: group, Size: size, CRC32C: crc, Shard: shard}, nil
}

// commitPut 은 새 needle 의 매핑과 볼륨 끝을 한 트랜잭션으로 커밋한다.
func (s *Store) commitPut(vol uint32, off, n int64, group uint32, id BlobID, size int64, crc uint32, shard *Shard) error {
	s.dbw.Lock()
	defer s.dbw.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	// 지워진 같은 id 의 행이 있으면 바꾼다(지워진 뒤 다시 복제되는 경우). 옛 needle 은 쓰레기로 남아 압축이 회수한다.
	shardIndex, logicalSize, k, m := shardColumns(shard)
	_, err1 := tx.Exec(`INSERT OR REPLACE INTO blobs(blob_id, group_id, format, volume_id, offset, length, crc32c, created_at,
		shard_index, logical_size, data_shards, parity_shards) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		id.String(), group, formatCurrent, vol, off, size, crc, time.Now().UnixMilli(), shardIndex, logicalSize, k, m)
	_, err2 := tx.Exec(`UPDATE volumes SET size = ? WHERE volume_id = ?`, off+n, vol)
	if err := errors.Join(err1, err2); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (s *Store) appendNeedle(f *os.File, off int64, group uint32, id BlobID, size int64, crc uint32, shard *Shard,
	body io.Reader) error {
	if _, err := f.WriteAt(encodeHeader(group, id, size, shard), off); err != nil {
		return err
	}
	w := io.NewOffsetWriter(f, dataOffset(formatCurrent, off))
	if n, err := io.CopyN(w, body, size); err != nil || n != size {
		return fmt.Errorf("볼륨 쓰기: %d/%d 바이트, %v", n, size, err)
	}
	if _, err := f.WriteAt(encodeFooter(formatCurrent, crc, size), dataOffset(formatCurrent, off)+size); err != nil {
		return err
	}
	return f.Sync()
}

// Blob 은 읽기용 핸들이다. 다 읽으면 Close 한다 — 그래야 압축이 은퇴시킨 볼륨 파일을 지울 수 있다.
type Blob struct {
	ID     BlobID
	Group  uint32
	Shard  *Shard // 소거 코드 조각이면 있다. Size 는 조각 크기다
	format int
	Size   int64
	CRC32C uint32
	volume *volumeHandle
	start  int64 // 볼륨 안 데이터 시작 위치
	closed sync.Once
	store  *Store
}

// Get 은 blob 을 찾는다. 없거나 삭제됐으면 ErrNotFound.
//
// 매핑을 읽은 직후 압축이 그 볼륨을 은퇴시킬 수 있다. 그러면 매핑을 다시 읽는다 — 은퇴는 새 위치를
// 커밋한 뒤에 일어나므로 다시 읽으면 새 위치가 나온다.
func (s *Store) Get(id BlobID) (*Blob, error) {
	for attempt := 0; attempt < 3; attempt++ {
		var vol uint32
		var off, length int64
		var crc, group uint32
		var format int
		var corruptAt sql.NullInt64
		var sc shardCols
		err := s.db.QueryRow(`SELECT volume_id, offset, length, crc32c, group_id, format, corrupt_at, `+shardSelect+`
			FROM blobs WHERE blob_id = ? AND deleted_at IS NULL`,
			id.String()).Scan(append([]any{&vol, &off, &length, &crc, &group, &format, &corruptAt}, sc.dest()...)...)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		if corruptAt.Valid {
			return nil, ErrCorruptBlob
		}
		h, err := s.handles.acquire(vol)
		if errors.Is(err, errRetired) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return &Blob{ID: id, Group: group, Shard: sc.shard(), format: format, Size: length, CRC32C: crc, volume: h,
			start: dataOffset(format, off), store: s}, nil
	}
	return nil, fmt.Errorf("blob %s: 볼륨이 연달아 은퇴해 읽을 수 없다", id)
}

// Close 는 볼륨 참조를 돌려준다. 여러 번 불러도 된다.
func (b *Blob) Close() {
	b.closed.Do(func() { b.store.handles.release(b.volume) })
}

// Range 는 [start, end) 바이트를 읽는 Reader 다. 체크섬은 검증하지 않는다(검증은 ReadVerified·Verified, verify.go).
func (b *Blob) Range(start, end int64) io.Reader {
	return io.NewSectionReader(b.volume.f, b.start+start, end-start)
}

type crcReader struct {
	r          io.Reader
	h          hash.Hash32
	want       uint32
	onMismatch func()
}

func (c *crcReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.h.Write(p[:n])
	if errors.Is(err, io.EOF) && c.h.Sum32() != c.want {
		if c.onMismatch != nil {
			c.onMismatch()
		}
		return n, ErrChecksum
	}
	return n, err
}

// Lookup 은 살아 있고 손상되지 않은 사본이 있는지와 그 크기·CRC·조각 정체를 본다(재복제가 이미 가진 blob 을 건너뛸 때).
func (s *Store) Lookup(id BlobID) (BlobMeta, bool, error) {
	meta := BlobMeta{ID: id}
	var sc shardCols
	err := s.db.QueryRow(`SELECT length, crc32c, `+shardSelect+` FROM blobs
		WHERE blob_id = ? AND deleted_at IS NULL AND corrupt_at IS NULL`,
		id.String()).Scan(append([]any{&meta.Size, &meta.CRC32C}, sc.dest()...)...)
	if errors.Is(err, sql.ErrNoRows) {
		return meta, false, nil
	}
	meta.Shard = sc.shard()
	return meta, err == nil, err
}

// DropGroup 은 그룹의 모든 blob 에 삭제 표시를 한다. 이 노드가 그 그룹의 구성원에서 대체된 뒤에 쓴다
// (spec 8.4절). 표시한 수를 돌려준다.
//
// 공간은 압축이 회수하는데, 압축은 봉인된 볼륨만 다룬다. 그룹 하나는 한꺼번에 생긴 큰 쓰레기이므로 쓰기 볼륨에
// 지운 사본이 있으면 지금 봉인해 다음 압축이 회수하게 한다(안 그러면 쓰기 볼륨이 찰 때까지 남는다).
// 쓰는 중인 볼륨은 그 쓰기가 끝날 때 봉인된다.
func (s *Store) DropGroup(group uint32) (int64, error) {
	s.dbw.Lock()
	res, err := s.db.Exec(`UPDATE blobs SET deleted_at = ? WHERE group_id = ? AND deleted_at IS NULL`,
		time.Now().UnixMilli(), group)
	s.dbw.Unlock()
	if err != nil {
		return 0, err
	}
	dropped, err := res.RowsAffected()
	if err != nil || dropped == 0 {
		return dropped, err
	}
	rows, err := s.db.Query(`SELECT DISTINCT b.volume_id FROM blobs b JOIN volumes v ON v.volume_id = b.volume_id
		WHERE v.sealed = 0 AND b.group_id = ? AND b.deleted_at IS NOT NULL`, group)
	if err != nil {
		return dropped, err
	}
	var ids []uint32
	for rows.Next() {
		var id uint32
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return dropped, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return dropped, err
	}
	return dropped, s.sealVolumes(ids)
}

// Delete 는 blob 에 삭제 표시를 한다. 없어도 오류가 아니다. 공간은 2차 GC 가 회수한다.
func (s *Store) Delete(id BlobID) error {
	s.dbw.Lock()
	defer s.dbw.Unlock()
	_, err := s.db.Exec(`UPDATE blobs SET deleted_at = ? WHERE blob_id = ? AND deleted_at IS NULL`,
		time.Now().UnixMilli(), id.String())
	return err
}
