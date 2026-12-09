// Package store 는 데이터 노드의 저장 엔진이다(spec/objstore-design.md 3절).
//
// blob 을 큰 볼륨 파일 끝에 needle 형식으로 이어 붙이고, blob 이 어느 볼륨의 어디에 있는지는
// 노드 로컬 SQLite(object_mapping)에 적는다. 교재 9장의 "읽기·쓰기 파일 + object_mapping" 그대로다.
package store

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
)

// needle 디스크 형식:
//
//	magic(4) | blob_id(16) | length(8, big endian) | data(length) | crc32c(4) | padding → 8바이트 정렬
//
// 헤더에 blob_id 와 길이를 넣어 두므로 data.db 를 잃어도 볼륨을 앞에서부터 읽어 매핑을 다시
// 만들 수 있다(RebuildIndex). 체크섬은 CPU 가속이 되는 CRC32C(Castagnoli)다.
const (
	needleMagic      uint32 = 0x4F424A4E // "OBJN"
	needleHeaderSize        = 4 + 16 + 8
	needleFooterSize        = 4
	needleAlign             = 8
)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

var errBadNeedle = errors.New("needle 헤더가 올바르지 않다")

// needleSize 는 데이터 length 바이트짜리 needle 이 볼륨에서 차지하는 전체 크기(패딩 포함)다.
func needleSize(length int64) int64 {
	n := int64(needleHeaderSize) + length + needleFooterSize
	if r := n % needleAlign; r != 0 {
		n += needleAlign - r
	}
	return n
}

// dataOffset 은 needle 시작 위치로부터 데이터가 시작하는 위치다.
func dataOffset(needleStart int64) int64 { return needleStart + needleHeaderSize }

func encodeHeader(id BlobID, length int64) []byte {
	h := make([]byte, needleHeaderSize)
	binary.BigEndian.PutUint32(h[0:4], needleMagic)
	copy(h[4:20], id[:])
	binary.BigEndian.PutUint64(h[20:28], uint64(length))
	return h
}

func decodeHeader(h []byte) (BlobID, int64, error) {
	var id BlobID
	if len(h) < needleHeaderSize || binary.BigEndian.Uint32(h[0:4]) != needleMagic {
		return id, 0, errBadNeedle
	}
	copy(id[:], h[4:20])
	length := int64(binary.BigEndian.Uint64(h[20:28]))
	if length < 0 {
		return id, 0, errBadNeedle
	}
	return id, length, nil
}

// encodeFooter 는 crc 와 8바이트 정렬 패딩을 만든다.
func encodeFooter(crc uint32, length int64) []byte {
	pad := needleSize(length) - needleHeaderSize - length - needleFooterSize
	f := make([]byte, needleFooterSize+pad)
	binary.BigEndian.PutUint32(f[0:4], crc)
	return f
}
