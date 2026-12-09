package store

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
)

// BlobID 는 blob 의 UUID(v4) 다. 데이터 노드가 만든다 — 교재에서 데이터 저장소가 UUID 를 돌려주는 것과 같다.
type BlobID [16]byte

var ErrBadBlobID = errors.New("blob id 형식이 올바르지 않다")

func NewBlobID() BlobID {
	var id BlobID
	if _, err := rand.Read(id[:]); err != nil {
		panic(err) // crypto/rand 는 실패하지 않는다(Go 1.24+). 실패하면 계속할 수 없다.
	}
	id[6] = (id[6] & 0x0f) | 0x40 // version 4
	id[8] = (id[8] & 0x3f) | 0x80 // variant 10
	return id
}

// String 은 8-4-4-4-12 소문자 형식이다.
func (id BlobID) String() string {
	var b [36]byte
	hex.Encode(b[0:8], id[0:4])
	b[8] = '-'
	hex.Encode(b[9:13], id[4:6])
	b[13] = '-'
	hex.Encode(b[14:18], id[6:8])
	b[18] = '-'
	hex.Encode(b[19:23], id[8:10])
	b[23] = '-'
	hex.Encode(b[24:36], id[10:16])
	return string(b[:])
}

func ParseBlobID(s string) (BlobID, error) {
	var id BlobID
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return id, ErrBadBlobID
	}
	raw := s[0:8] + s[9:13] + s[14:18] + s[19:23] + s[24:36]
	if _, err := hex.Decode(id[:], []byte(raw)); err != nil {
		return id, ErrBadBlobID
	}
	return id, nil
}
