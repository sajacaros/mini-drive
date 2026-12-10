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

// needle 디스크 형식. 새로 쓰는 needle 은 모두 v3 이고, 그 전에 쓴 v1·v2 도 그대로 읽는다.
//
//	v1: "OBJN"(4) | blob_id(16) | length(8)                       | data | crc32c(4) | 8바이트 정렬 패딩
//	v2: "OBJ2"(4) | blob_id(16) | length(8) | group(4)            | data | crc32c(4) | 8바이트 정렬 패딩
//	v3: "OBJ3"(4) | blob_id(16) | length(8) | group(4) | shard(12) | data | crc32c(4) | 8바이트 정렬 패딩
//	    shard = flags(1) | shard_index(1) | k(1) | m(1) | logical_size(8)
//	    flags 의 0번 비트가 0 이면 통째 blob(나머지 11바이트는 0), 1 이면 소거 코드 조각이다.
//	    k·m 이 0 이면 부호를 모른다(부호를 싣지 않은 옛 주 노드가 보낸 조각).
//
// 헤더에 blob_id·길이·그룹·조각 정보를 넣어 두므로 data.db 를 잃어도 볼륨을 앞에서부터 읽어 매핑을 다시 만들
// 수 있다(RebuildIndex). 그룹은 3차의 복제 그룹(spec 10.2절), 조각 정보는 소거 코드(10.9·10.11절, 3-5 에서
// v3 로 헤더에 들였다)다. 체크섬은 CPU 가속이 되는 CRC32C 다. 부호는 k+m ≤ 32 라 한 바이트씩이면 된다.
const (
	formatV1 = 1
	formatV2 = 2
	formatV3 = 3

	// formatCurrent 는 새로 쓰는 needle 의 형식이다.
	formatCurrent = formatV3

	magicV1 uint32 = 0x4F424A4E // "OBJN"
	magicV2 uint32 = 0x4F424A32 // "OBJ2"
	magicV3 uint32 = 0x4F424A33 // "OBJ3"

	shardFlag = 1 << 0

	needleFooterSize = 4
	needleAlign      = 8

	// maxHeaderSize 는 헤더를 읽을 때 쓰는 버퍼 크기다(어느 형식인지 모를 때).
	maxHeaderSize = 44
)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

var errBadNeedle = errors.New("needle 헤더가 올바르지 않다")

func headerSize(format int) int64 {
	switch format {
	case formatV1:
		return 28
	case formatV2:
		return 32
	default:
		return 44
	}
}

// needleSize 는 데이터 length 바이트짜리 needle 이 볼륨에서 차지하는 전체 크기(패딩 포함)다.
func needleSize(format int, length int64) int64 {
	n := headerSize(format) + length + needleFooterSize
	if r := n % needleAlign; r != 0 {
		n += needleAlign - r
	}
	return n
}

// needleSizeSQL 은 needleSize 와 같은 계산을 SQL 로 한 것이다(blobs 표의 format·length 열을 쓴다).
const needleSizeSQL = `(((CASE format WHEN 1 THEN 28 WHEN 2 THEN 32 ELSE 44 END) + length + 4 + 7) / 8) * 8`

// dataOffset 은 needle 시작 위치로부터 데이터가 시작하는 위치다.
func dataOffset(format int, needleStart int64) int64 { return needleStart + headerSize(format) }

// encodeHeader 는 v3 헤더를 만든다. shard 가 nil 이면 통째 blob 이다.
func encodeHeader(group uint32, id BlobID, length int64, shard *Shard) []byte {
	h := make([]byte, headerSize(formatV3))
	binary.BigEndian.PutUint32(h[0:4], magicV3)
	copy(h[4:20], id[:])
	binary.BigEndian.PutUint64(h[20:28], uint64(length))
	binary.BigEndian.PutUint32(h[28:32], group)
	if shard != nil {
		h[32] = shardFlag
		h[33] = byte(shard.Index)
		h[34] = byte(shard.DataShards)
		h[35] = byte(shard.ParityShards)
		binary.BigEndian.PutUint64(h[36:44], uint64(shard.LogicalSize))
	}
	return h
}

// validShard 는 조각 정보를 v3 헤더에 담을 수 있는지 본다(번호·부호가 한 바이트, 원래 크기가 음수가 아님).
func validShard(sh *Shard) bool {
	if sh == nil {
		return true
	}
	return sh.Index >= 0 && sh.Index < 256 && sh.DataShards >= 0 && sh.DataShards < 256 &&
		sh.ParityShards >= 0 && sh.ParityShards < 256 && sh.LogicalSize >= 0
}

// needleHeader 는 디스크에서 읽은 헤더다. v1 은 그룹이 없어 legacyGroup 으로 본다. shard 는 v3 조각에만 있다
// (v1·v2 조각은 헤더만으로 조각인지 알 수 없다).
type needleHeader struct {
	format int
	group  uint32
	id     BlobID
	length int64
	shard  *Shard
}

// legacyGroup 은 그룹이 생기기 전(v1) 데이터가 속하는 그룹이다 — 단일 노드 시절의 데이터를 그룹 1 로 옮긴다.
const legacyGroup uint32 = 1

// decodeHeader 는 h 앞부분에서 헤더를 읽는다. h 는 그 형식의 헤더 크기 이상이어야 한다(남는 뒤쪽은 무시).
func decodeHeader(h []byte) (needleHeader, error) {
	var nh needleHeader
	if len(h) < int(headerSize(formatV1)) {
		return nh, errBadNeedle
	}
	switch binary.BigEndian.Uint32(h[0:4]) {
	case magicV1:
		nh.format, nh.group = formatV1, legacyGroup
	case magicV2:
		if len(h) < int(headerSize(formatV2)) {
			return nh, errBadNeedle
		}
		nh.format, nh.group = formatV2, binary.BigEndian.Uint32(h[28:32])
	case magicV3:
		if len(h) < int(headerSize(formatV3)) {
			return nh, errBadNeedle
		}
		nh.format, nh.group = formatV3, binary.BigEndian.Uint32(h[28:32])
		switch h[32] {
		case 0:
		case shardFlag:
			logical := int64(binary.BigEndian.Uint64(h[36:44]))
			if logical < 0 {
				return nh, errBadNeedle
			}
			nh.shard = &Shard{Index: int(h[33]), DataShards: int(h[34]), ParityShards: int(h[35]), LogicalSize: logical}
		default:
			return nh, errBadNeedle
		}
	default:
		return nh, errBadNeedle
	}
	copy(nh.id[:], h[4:20])
	nh.length = int64(binary.BigEndian.Uint64(h[20:28]))
	if nh.length < 0 {
		return nh, errBadNeedle
	}
	return nh, nil
}

// encodeFooter 는 crc 와 8바이트 정렬 패딩을 만든다.
func encodeFooter(format int, crc uint32, length int64) []byte {
	pad := needleSize(format, length) - headerSize(format) - length - needleFooterSize
	f := make([]byte, needleFooterSize+pad)
	binary.BigEndian.PutUint32(f[0:4], crc)
	return f
}
