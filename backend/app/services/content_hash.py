"""파일 내용 해시 — 드라이브 업로드 중복 판정용 (같은 폴더·같은 이름·같은 내용이면 올리지 않는다).

정의(클라이언트 `frontend/src/lib/contentHash.ts` 와 반드시 같아야 한다):

    내용을 앞에서부터 8 MiB 조각으로 자른다(마지막 조각은 짧을 수 있고, 빈 파일은 조각 0개).
    content_hash = hex( SHA-256( SHA-256(조각1) ‖ SHA-256(조각2) ‖ … ) )

통째 SHA-256 이 아니라 조각 해시를 한 번 더 해시하는 이유:
  - 재개 업로드(1 GiB 초과)는 8 MiB 파트가 순서 없이, 여러 번에 나눠 도착한다. 조각 단위면 파트가
    올 때마다 그 파트만 해시해 두고 완료 때 합치면 되므로, 10 GB 를 다시 읽지 않는다.
  - 브라우저 crypto.subtle 은 스트리밍 해시가 없다. 조각 단위면 8 MiB 씩 병렬로 네이티브 해시를
    돌릴 수 있어 큰 파일도 메모리 수십 MB 로 빠르게 끝난다.

조각 크기는 재개 업로드 파트 크기(settings.resumable_part_size 기본 8 MiB)와 같아야 파트 해시를
그대로 쓸 수 있다. 다르게 설정된 환경에서는 재개 업로드 파일의 해시를 비워 둔다(uploads.py).
"""

from __future__ import annotations

import asyncio
import hashlib
from collections.abc import Iterable, Iterator
from typing import BinaryIO

from starlette.datastructures import UploadFile

HASH_CHUNK = 8 * 1024 * 1024


def combine(chunk_digests: Iterable[bytes]) -> str:
    """조각 다이제스트(각 32바이트, 순서대로)를 최종 content_hash 로 합친다."""
    outer = hashlib.sha256()
    for d in chunk_digests:
        outer.update(d)
    return outer.hexdigest()


def chunk_digest(data: bytes) -> bytes:
    return hashlib.sha256(data).digest()


def _rechunk(stream: Iterable[bytes]) -> Iterator[bytes]:
    """임의 크기 청크 스트림을 정확히 HASH_CHUNK 경계로 다시 자른다."""
    buf = bytearray()
    for piece in stream:
        buf += piece
        while len(buf) >= HASH_CHUNK:
            yield bytes(buf[:HASH_CHUNK])
            del buf[:HASH_CHUNK]
    if buf:
        yield bytes(buf)


def hash_stream(stream: Iterable[bytes]) -> str:
    return combine(chunk_digest(c) for c in _rechunk(stream))


def hash_fileobj(f: BinaryIO) -> str:
    """파일 객체를 처음부터 끝까지 읽어 해시한다. 끝나면 위치를 처음으로 되돌린다."""
    f.seek(0)

    def reader() -> Iterator[bytes]:
        while True:
            data = f.read(HASH_CHUNK)
            if not data:
                return
            yield data

    try:
        return hash_stream(reader())
    finally:
        f.seek(0)


async def hash_upload(upload: UploadFile) -> str:
    """업로드 스풀 파일을 해시한다(디스크 읽기 + CPU 라 스레드에서)."""
    return await asyncio.to_thread(hash_fileobj, upload.file)
