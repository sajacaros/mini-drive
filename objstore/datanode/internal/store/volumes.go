package store

import (
	"errors"
	"os"
	"sync"
)

// errRetired 는 압축으로 은퇴한 볼륨을 새로 열려고 할 때 난다. 매핑을 다시 읽으면 새 위치가 나온다.
var errRetired = errors.New("은퇴한 볼륨이다")

// volumeHandle 은 읽기용으로 연 볼륨 파일이다. refs 는 지금 이 파일을 읽고 있는 Blob 수다.
type volumeHandle struct {
	id      uint32
	path    string
	f       *os.File
	refs    int
	retired bool
}

// volumeHandles 는 읽기용 볼륨 파일 핸들을 참조 수와 함께 관리한다(spec/objstore-design.md 9.2절).
// 압축이 볼륨을 은퇴시켜도 그 파일을 읽는 요청이 모두 끝날 때까지 닫지도 지우지도 않는다.
type volumeHandles struct {
	dir  string
	mu   sync.Mutex
	open map[uint32]*volumeHandle
}

func newVolumeHandles(dir string) *volumeHandles {
	return &volumeHandles{dir: dir, open: map[uint32]*volumeHandle{}}
}

// acquire 는 볼륨 파일을 열고(이미 열렸으면 그대로) 참조 수를 하나 올린다.
func (h *volumeHandles) acquire(id uint32) (*volumeHandle, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if v := h.open[id]; v != nil {
		if v.retired {
			return nil, errRetired
		}
		v.refs++
		return v, nil
	}
	path := volumePath(h.dir, id)
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errRetired
	}
	if err != nil {
		return nil, err
	}
	v := &volumeHandle{id: id, path: path, f: f, refs: 1}
	h.open[id] = v
	return v, nil
}

// release 는 참조 수를 내린다. 은퇴한 볼륨의 마지막 참조였으면 파일을 닫고 지운다.
func (h *volumeHandles) release(v *volumeHandle) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v.refs--
	if v.retired && v.refs == 0 {
		h.dispose(v)
	}
}

// retire 는 볼륨을 은퇴시킨다. 읽는 중인 요청이 없으면 바로 지우고, 있으면 마지막 release 가 지운다.
func (h *volumeHandles) retire(id uint32) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	v := h.open[id]
	if v == nil {
		return removeIfExists(volumePath(h.dir, id))
	}
	v.retired = true
	if v.refs == 0 {
		h.dispose(v)
	}
	return nil
}

func (h *volumeHandles) dispose(v *volumeHandle) {
	v.f.Close()
	removeIfExists(v.path)
	delete(h.open, v.id)
}

func (h *volumeHandles) closeAll() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	var errs []error
	for id, v := range h.open {
		errs = append(errs, v.f.Close())
		delete(h.open, id)
	}
	return errors.Join(errs...)
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
