"""업로드 중복 판정(content_hash + /api/files/upload-check) 통합 검증 (pytest 미수집).

시나리오: 단일 업로드 해시 기록 → 판정 new/need_hash/same/differs(크기·내용)/blocked →
하위 경로 판정 → 새 버전 업로드 후 해시 갱신 → 버전 복구 시 옛 해시 복귀 → 배치 업로드 해시 →
재개 업로드(파트 순서 뒤섞음) 해시가 클라이언트 정의와 일치 → 해시 없는 옛 파일은 differs →
backfill-content-hash 로 채워진 뒤 same.

env: DATABASE_URL / REDIS_URL / S3_ENDPOINT / S3_BUCKET. 재개 업로드 검증을 위해
RESUMABLE_PART_SIZE 는 기본값(8 MiB)이어야 한다. `python -m tests.integration_dedupe`.
"""

from __future__ import annotations

import asyncio
import hashlib
import os
import sys

import httpx
from httpx import ASGITransport
from sqlalchemy import select, update

import app.models  # noqa: F401 - 전체 모델을 metadata 에 등록
from app.cli import _backfill_content_hash
from app.core.config import settings
from app.core.database import Base, SessionFactory, engine
from app.core.redis import redis_client
from app.main import app
from app.models import File, FileVersion
from app.services.storage import storage_service
from tests._bootstrap import register_active, setup_admin
from tests._dbreset import stamp_alembic_head

ALICE = {"email": "alice@example.com", "password": "Passw0rd!", "display_name": "Alice"}
CHUNK = 8 * 1024 * 1024


def _ok(msg: str) -> None:
    print(f"  [PASS] {msg}")


def expected_hash(data: bytes) -> str:
    """클라이언트(frontend/src/lib/contentHash.ts)와 같은 정의를 독립적으로 다시 구현한다."""
    digests = b"".join(
        hashlib.sha256(data[i : i + CHUNK]).digest() for i in range(0, len(data), CHUNK)
    )
    return hashlib.sha256(digests).hexdigest()


async def _reset() -> None:
    async with engine.begin() as conn:
        await conn.run_sync(Base.metadata.drop_all)
        await conn.run_sync(Base.metadata.create_all)
        await conn.run_sync(stamp_alembic_head)
    await redis_client.flushdb()
    storage_service.ensure_bucket()
    storage_service.delete_many(storage_service.list_keys())


async def _db_hash(file_id: int) -> str | None:
    async with SessionFactory() as s:
        return (await s.execute(select(File.content_hash).where(File.id == file_id))).scalar_one()


async def _check(
    c: httpx.AsyncClient, h: dict[str, str], items: list[dict], parent_id: int | None = None
) -> list[dict]:
    r = await c.post(
        "/api/files/upload-check", headers=h, json={"parent_id": parent_id, "items": items}
    )
    assert r.status_code == 200, r.text
    return r.json()["items"]


async def scenario() -> None:
    assert settings.resumable_part_size == CHUNK, (
        "RESUMABLE_PART_SIZE 를 기본값(8 MiB)으로 실행하라."
    )
    await _reset()

    transport = ASGITransport(app=app)
    async with httpx.AsyncClient(transport=transport, base_url="http://test", timeout=120) as c:
        _admin_h, code = await setup_admin(c)
        h, _uid = await register_active(c, code, ALICE)
        _ok("셋업 + alice 로그인")

        # 1. 단일 업로드는 해시를 기록한다.
        v1 = b"hello dedupe v1"
        r = await c.post(
            "/api/files/upload", headers=h, files={"file": ("a.txt", v1, "text/plain")}
        )
        assert r.status_code == 201, r.text
        fid = r.json()["id"]
        assert await _db_hash(fid) == expected_hash(v1)
        assert expected_hash(b"") == hashlib.sha256(b"").hexdigest()
        _ok("단일 업로드가 content_hash 를 기록 (정의 일치)")

        # 2. 판정 — 없는 이름 / 크기 같음+해시 없음 / 같음 / 크기 다름 / 내용 다름
        res = await _check(
            c,
            h,
            [
                {"path": "new.txt", "size": 3},
                {"path": "a.txt", "size": len(v1)},
                {"path": "a.txt", "size": len(v1), "content_hash": expected_hash(v1).upper()},
                {"path": "a.txt", "size": len(v1) + 1},
                {
                    "path": "a.txt",
                    "size": len(v1),
                    "content_hash": expected_hash(b"hello dedupe v2"),
                },
            ],
        )
        assert [x["status"] for x in res] == ["new", "need_hash", "same", "differs", "differs"], res
        assert res[2]["file_id"] == fid and res[2]["current_version"] == 1, res
        _ok("판정 new / need_hash / same(대소문자 무관) / differs(크기) / differs(내용)")

        # 3. 폴더·하위 경로
        r = await c.post("/api/files", headers=h, json={"name": "docs"})
        assert r.status_code == 201, r.text
        res = await _check(
            c,
            h,
            [
                {"path": "docs", "size": 1},
                {"path": "docs/x.txt", "size": 1},
                {"path": "a.txt/x.txt", "size": 1},
                {"path": "nope/deeper/x.txt", "size": 1},
                {"path": "../evil", "size": 1},
            ],
        )
        assert [x["status"] for x in res] == ["blocked", "new", "blocked", "new", "blocked"], res
        _ok("같은 이름 폴더·경로 중간 파일·잘못된 경로는 blocked, 없는 하위 경로는 new")

        # 4. 새 버전 업로드 → 해시 갱신, 버전 복구 → 옛 해시 복귀
        v2 = b"hello dedupe v2!!"
        r = await c.post(
            f"/api/files/{fid}/upload",
            headers=h,
            files={"file": ("a.txt", v2, "text/plain")},
            data={"base_version": "1"},
        )
        assert r.status_code == 201, r.text
        assert await _db_hash(fid) == expected_hash(v2)
        res = await _check(
            c, h, [{"path": "a.txt", "size": len(v2), "content_hash": expected_hash(v2)}]
        )
        assert res[0]["status"] == "same" and res[0]["current_version"] == 2, res
        r = await c.post(f"/api/files/{fid}/versions/1/restore", headers=h)
        assert r.status_code in (200, 201), r.text
        assert await _db_hash(fid) == expected_hash(v1)
        _ok("새 버전 업로드가 해시를 바꾸고, 버전 복구가 옛 해시를 되돌린다")

        # 5. 배치 업로드도 해시를 기록한다(하위 경로 판정 same 까지).
        body = b"batch body"
        r = await c.post(
            "/api/files/batch",
            headers=h,
            files=[("files", ("b.txt", body, "text/plain")), ("paths", (None, "docs/b.txt"))],
        )
        assert r.status_code == 200 and r.json()["succeeded"] == 1, r.text
        res = await _check(
            c, h, [{"path": "docs/b.txt", "size": len(body), "content_hash": expected_hash(body)}]
        )
        assert res[0]["status"] == "same", res
        _ok("배치 업로드 해시 기록 → 하위 경로 same")

        # 6. 재개 업로드 — 파트를 거꾸로·한 파트는 두 번 보내도 정의대로 합쳐진다.
        big = os.urandom(CHUNK * 2 + 12345)
        r = await c.post(
            "/api/files/uploads",
            headers=h,
            json={"filename": "big.bin", "total_size": len(big)},
        )
        assert r.status_code == 201, r.text
        sess = r.json()
        sid = sess["session_id"]
        parts = [big[i : i + CHUNK] for i in range(0, len(big), CHUNK)]
        order = [3, 1, 2]
        for n in order:
            r = await c.put(f"/api/files/uploads/{sid}/parts/{n}", headers=h, content=parts[n - 1])
            assert r.status_code == 200, r.text
        # 1번 파트 재전송(재시도 흉내) — 같은 내용이니 해시는 그대로여야 한다.
        r = await c.put(f"/api/files/uploads/{sid}/parts/1", headers=h, content=parts[0])
        assert r.status_code == 200, r.text
        r = await c.post(f"/api/files/uploads/{sid}/complete", headers=h)
        assert r.status_code == 201, r.text
        big_id = r.json()["id"]
        assert await _db_hash(big_id) == expected_hash(big)
        res = await _check(
            c, h, [{"path": "big.bin", "size": len(big), "content_hash": expected_hash(big)}]
        )
        assert res[0]["status"] == "same", res
        _ok("재개 업로드(파트 순서 뒤섞음·재전송) 해시가 정의와 일치")

        # 7. 해시 없는 옛 파일 → differs(모름은 묻는다) → backfill 후 same
        async with SessionFactory() as s:
            await s.execute(update(File).where(File.id == fid).values(content_hash=None))
            await s.execute(
                update(FileVersion).where(FileVersion.file_id == fid).values(content_hash=None)
            )
            await s.commit()
        res = await _check(
            c, h, [{"path": "a.txt", "size": len(v1), "content_hash": expected_hash(v1)}]
        )
        assert res[0]["status"] == "differs", res
        assert await _backfill_content_hash(limit=None) == 0
        assert await _db_hash(fid) == expected_hash(v1)
        res = await _check(
            c, h, [{"path": "a.txt", "size": len(v1), "content_hash": expected_hash(v1)}]
        )
        assert res[0]["status"] == "same", res
        async with SessionFactory() as s:
            left = (
                await s.execute(select(FileVersion.id).where(FileVersion.content_hash.is_(None)))
            ).all()
        assert left == [], left
        _ok("해시 없는 파일은 differs, backfill-content-hash 뒤 same (모든 버전 채움)")

        # 8. 권한 — 남의 폴더에는 판정도 못 한다.
        r = await c.post(
            "/api/files/upload-check",
            headers=h,
            json={"parent_id": 999999, "items": [{"path": "a.txt", "size": 1}]},
        )
        assert r.status_code in (403, 404), r.text
        _ok("없는/권한 없는 폴더는 거부")

    await engine.dispose()
    await redis_client.aclose()
    print("\n업로드 중복 판정 통합 시나리오 전체 통과.")


def main() -> int:
    try:
        asyncio.run(scenario())
    except AssertionError as exc:
        print(f"\n[FAIL] {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
