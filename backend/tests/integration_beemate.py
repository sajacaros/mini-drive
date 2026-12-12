"""BeeMate 통합 검증 (실제 postgres+redis+objectStorage 필요, pytest 미수집). spec/beemate.md.

시나리오: alice/bob 준비 → alice 기기 등록·이름·★·숨김 → bob 은 alice 기기가 404 → 스트림(온라인,
devices 신호, 겹친 재접속) → 폰→PC 전송 = 보낸 사람 드라이브 BeeMate 폴더(가입 때 생성)의 파일,
할당량 포함 → 밀린 목록 → 내려받기(X-Accel-Redirect) → 받음 확인(받음 표시, 파일은 남음) → 같은
이름 "(1)" → 크기·할당량 상한 → 30일 뒤 알림 숨김·폴더 파일 휴지통(옮긴 파일은 남김) → 휴지통 파일의
알림 제외 → 폴더를 지우면 다시 만듦 → 오래 안 쓴 기기 정리 → 기기 삭제(파일은 남음).

SSE 는 httpx ASGITransport 가 응답을 끝까지 모으려 해 무한 스트림을 못 받으므로, 라우트 대신
서비스의 생성기를 직접 돌린다(라우트는 소유 확인 후 그 생성기를 그대로 넘긴다).

env: DATABASE_URL / REDIS_URL / S3_ENDPOINT / S3_BUCKET. `python -m tests.integration_beemate`.
"""

from __future__ import annotations

import asyncio
import json
import sys
from datetime import UTC, datetime, timedelta

import httpx
from httpx import ASGITransport
from sqlalchemy import select, text

import app.models  # noqa: F401 - 전체 모델을 metadata 에 등록
from app.core.database import Base, SessionFactory, engine
from app.core.redis import redis_client
from app.main import app
from app.models import BeemateFolder, BeemateTransfer, File, User
from app.services import beemate as beemate_service
from app.services.storage import storage_service
from tests._bootstrap import register_active, setup_admin
from tests._dbreset import stamp_alembic_head

ALICE = {"email": "alice@example.com", "password": "Passw0rd!", "display_name": "Alice"}
BOB = {"email": "bob@example.com", "password": "Passw0rd!", "display_name": "Bob"}

PHOTO = b"\x89PNG\r\n\x1a\n" + b"P" * 4096


def _ok(msg: str) -> None:
    print(f"  [PASS] {msg}")


async def _reset() -> None:
    async with engine.begin() as conn:
        await conn.run_sync(Base.metadata.drop_all)
        await conn.run_sync(Base.metadata.create_all)
        await conn.run_sync(stamp_alembic_head)
    await redis_client.flushdb()
    storage_service.ensure_bucket()
    storage_service.delete_many(storage_service.list_keys())


async def _send(
    c: httpx.AsyncClient,
    h: dict[str, str],
    to: int,
    name: str = "photo.png",
    payload: bytes = PHOTO,
    mime: str = "image/png",
    frm: int | None = None,
) -> httpx.Response:
    data = {"to_device_id": str(to)}
    if frm is not None:
        data["from_device_id"] = str(frm)
    return await c.post(
        "/api/beemate/transfers", headers=h, files={"file": (name, payload, mime)}, data=data
    )


async def _row(transfer_id: int) -> BeemateTransfer | None:
    async with SessionFactory() as s:
        return await s.get(BeemateTransfer, transfer_id)


async def _storage_used(user_id: int) -> int:
    async with SessionFactory() as s:
        return (await s.execute(select(User).where(User.id == user_id))).scalar_one().storage_used


async def _backdate(transfer_id: int, days: int) -> None:
    """전송 알림과 그 파일을 days 일 전에 만든 것으로."""
    async with SessionFactory() as s:
        ts = datetime.now(UTC) - timedelta(days=days)
        await s.execute(
            text("UPDATE beemate_transfers SET created_at = :ts WHERE id = :id"),
            {"ts": ts, "id": transfer_id},
        )
        await s.execute(
            text(
                "UPDATE files SET created_at = :ts WHERE id = "
                "(SELECT file_id FROM beemate_transfers WHERE id = :id)"
            ),
            {"ts": ts, "id": transfer_id},
        )
        await s.commit()


async def _file(file_id: int) -> File | None:
    async with SessionFactory() as s:
        return await s.get(File, file_id)


async def _folder_id(user_id: int) -> int:
    async with SessionFactory() as s:
        row = await s.get(BeemateFolder, user_id)
        assert row is not None, "BeeMate 폴더 매핑이 없다"
        return row.folder_id


async def scenario() -> None:
    await _reset()
    settings = beemate_service.settings
    settings.beemate_retention_days = 30
    settings.beemate_max_file_bytes = 64 * 1024

    transport = ASGITransport(app=app)
    async with httpx.AsyncClient(transport=transport, base_url="http://test", timeout=60) as c:
        _admin_h, code = await setup_admin(c)
        alice_h, alice_id = await register_active(c, code, ALICE)
        bob_h, _bob_id = await register_active(c, code, BOB)
        _ok("셋업 + alice/bob 가입")

        # 1. 자동 등록(upsert) · 이름 · 즐겨찾기 · 숨김 · 정렬
        dev = "/api/beemate/devices"
        galaxy = {"client_id": "phone-0001", "name": " 갤럭시 ", "platform": "android"}
        r = await c.post(dev, headers=alice_h, json=galaxy)
        assert r.status_code == 200, r.text
        phone = r.json()["id"]
        assert r.json()["name"] == "갤럭시", r.json()
        r = await c.post(dev, headers=alice_h, json={**galaxy, "name": "다른 이름"})
        assert r.json()["id"] == phone and r.json()["name"] == "갤럭시", r.text  # 덮어쓰지 않음
        pc_req = {"client_id": "pc-browser-1", "name": "Windows · Chrome", "platform": "web"}
        pc = (await c.post(dev, headers=alice_h, json=pc_req)).json()["id"]
        old = {"client_id": "old-laptop-1", "name": "옛 노트북", "platform": "web"}
        laptop = (await c.post(dev, headers=alice_h, json=old)).json()["id"]
        r = await c.post(dev, headers=alice_h, json={**pc_req, "client_id": "bad id"})
        assert r.status_code == 422, r.text
        r = await c.post(dev, headers=alice_h, json={**pc_req, "platform": "symbian"})
        assert r.status_code == 422, r.text

        r = await c.patch(f"{dev}/{pc}", headers=alice_h, json={"name": "내 PC"})
        assert r.status_code == 200 and r.json()["name"] == "내 PC", r.text
        r = await c.patch(f"{dev}/{laptop}", headers=alice_h, json={"is_favorite": True})
        assert r.json()["is_favorite"] is True, r.text
        r = await c.patch(f"{dev}/{pc}", headers=alice_h, json={})
        assert r.status_code == 422, r.text
        # 보낼 곳 목록 = 즐겨찾기(꺼져 있어도) + 켜진 기기. 지금은 아무것도 안 켜져 있다.
        r = await c.get(dev, headers=alice_h)
        assert [d["id"] for d in r.json()] == [laptop], r.text
        # 관리 목록은 전부 — 즐겨찾기 → 나머지 등록 순
        r = await c.get(f"{dev}?all=true", headers=alice_h)
        assert [d["id"] for d in r.json()] == [laptop, phone, pc], r.text
        # 숨긴 기기는 즐겨찾기여도 보낼 곳에서 빠진다
        await c.patch(f"{dev}/{laptop}", headers=alice_h, json={"is_hidden": True})
        assert (await c.get(dev, headers=alice_h)).json() == []
        r = await c.get(f"{dev}?all=true", headers=alice_h)
        assert [d["id"] for d in r.json()] == [laptop, phone, pc], r.text
        await c.patch(f"{dev}/{laptop}", headers=alice_h, json={"is_hidden": False})
        _ok("자동 등록(upsert, 이름 보존) · 이름 · 즐겨찾기 · 숨김 · 보낼 곳 = ★ + 켜짐")

        # 2. 남의 기기는 404 (존재를 흘리지 않는다). 같은 client_id 도 사용자별로 따로다.
        assert (await c.get(dev, headers=bob_h)).json() == []
        r = await c.patch(f"{dev}/{pc}", headers=bob_h, json={"name": "탈취"})
        assert r.status_code == 404, r.text
        assert (await _send(c, bob_h, to=pc)).status_code == 404
        r = await c.get(f"/api/beemate/transfers?device_id={pc}", headers=bob_h)
        assert r.status_code == 404, r.text
        r = await c.post(dev, headers=bob_h, json=pc_req)
        assert r.status_code == 200 and r.json()["id"] != pc, r.text
        _ok("bob 은 alice 기기를 볼 수도 보낼 수도 없다(404), client_id 는 사용자별")

        # 3. PC 스트림 → hello · 온라인(켜진 기기가 위로) → 보내면 내용 없는 pending 신호
        async def next_data(st, *, skip_devices: bool = True) -> dict:
            """주석(: ping)과 — 원하면 — devices 신호를 건너뛰고 다음 data 프레임."""
            while True:
                frame = await asyncio.wait_for(anext(st), timeout=40)
                if frame.startswith(":"):
                    continue
                body = json.loads(frame[len("data: ") :])
                if skip_devices and body == {"type": "devices"}:
                    continue
                return body

        # 폰 스트림을 먼저 열어 둔다
        # — 다른 기기의 접속·끊김·이름 바꾸기가 devices 신호로 실시간 온다
        phone_stream = beemate_service.subscribe_device_events(phone, alice_id)
        assert await anext(phone_stream) == ": connected\n\n"
        assert (await next_data(phone_stream))["type"] == "hello"

        stream = beemate_service.subscribe_device_events(pc, alice_id)
        assert await anext(stream) == ": connected\n\n"
        hello = json.loads((await anext(stream))[len("data: ") :])
        assert hello == {"type": "hello", "device_id": pc}, hello
        assert await next_data(phone_stream, skip_devices=False) == {"type": "devices"}  # pc 접속
        r = await c.get(dev, headers=alice_h)
        # 켜진 pc·phone 이 보낼 곳에 나타난다(★ laptop 은 꺼져 있어도).
        got = {(d["id"], d["online"]) for d in r.json()}
        assert got == {(laptop, False), (pc, True), (phone, True)}, r.text

        r = await c.patch(f"{dev}/{laptop}", headers=alice_h, json={"name": "노트북"})
        assert r.status_code == 200, r.text
        assert await next_data(phone_stream, skip_devices=False) == {"type": "devices"}  # 이름 바꿈
        _ok("devices 신호: 다른 기기 접속·이름 바꾸기가 실시간으로 온다")

        r = await _send(c, alice_h, to=pc, frm=phone)
        assert r.status_code == 201, r.text
        sent = r.json()
        assert sent["name"] == "photo.png" and sent["size"] == len(PHOTO), sent
        assert sent["from_device_id"] == phone and sent["to_device_id"] == pc
        assert await next_data(stream) == {"type": "pending"}

        # 재접속이 겹쳐도(새 연결이 먼저 붙고 옛 연결이 늦게 끝남) 켜짐이 유지된다
        stream2 = beemate_service.subscribe_device_events(pc, alice_id)
        assert await anext(stream2) == ": connected\n\n"
        await anext(stream2)  # hello
        await stream.aclose()
        still = await redis_client.get(beemate_service.online_key(pc))
        assert still is not None, "옛 연결이 새 연결의 켜짐을 지웠다"
        await stream2.aclose()
        assert await redis_client.get(beemate_service.online_key(pc)) is None
        assert await next_data(phone_stream, skip_devices=False) == {"type": "devices"}  # pc 끊김
        await phone_stream.aclose()
        _ok("스트림: hello·온라인, pending, 겹친 재접속에도 켜짐 유지, 닫으면 오프라인 + devices")

        # 4. 계정을 만들 때 BeeMate 폴더가 생기고,
        #    보낸 파일은 그 폴더의 드라이브 파일이다(할당량 포함)
        folder_id = await _folder_id(alice_id)
        folder = await _file(folder_id)
        assert folder is not None and folder.is_folder and folder.name == "BeeMate", folder
        f1 = await _file(sent["file_id"])
        assert f1 is not None and f1.parent_folder_id == folder_id and f1.name == "photo.png"
        assert storage_service.get_bytes(f1.file_key) == PHOTO
        assert await _storage_used(alice_id) == len(PHOTO)
        r = await c.get(f"/api/files?parentId={folder_id}", headers=alice_h)
        assert r.status_code == 200 and "photo.png" in r.text, r.text
        _ok("BeeMate 폴더(가입 때 생성)에 드라이브 파일로 저장, 할당량에 포함")

        # 5. 밀린 목록 · 내려받기 · 받음 확인 = delivered_at (파일은 남는다)
        r = await c.get(f"/api/beemate/transfers?device_id={pc}", headers=alice_h)
        assert [t["id"] for t in r.json()] == [sent["id"]], r.text
        r = await c.get(f"/api/beemate/transfers?device_id={phone}", headers=alice_h)
        assert r.json() == [], r.text
        r = await c.get(f"/api/beemate/transfers/{sent['id']}/content", headers=alice_h)
        assert r.status_code == 200, r.text
        assert r.headers["x-accel-redirect"], r.headers
        assert "photo.png" in r.headers["content-disposition"]
        r = await c.get(f"/api/beemate/transfers/{sent['id']}/content", headers=bob_h)
        assert r.status_code == 404, r.text
        r = await c.delete(f"/api/beemate/transfers/{sent['id']}", headers=alice_h)
        assert r.status_code == 204, r.text
        row = await _row(sent["id"])
        assert row is not None and row.delivered_at is not None
        r = await c.get(f"/api/beemate/transfers?device_id={pc}", headers=alice_h)
        assert r.json() == [], r.text
        assert await _file(sent["file_id"]) is not None and storage_service.exists(f1.file_key)
        r = await c.delete(f"/api/beemate/transfers/{sent['id']}", headers=alice_h)
        assert r.status_code == 204, r.text  # 두 번 불러도 같다
        r = await c.delete(f"/api/beemate/transfers/{sent['id']}", headers=bob_h)
        assert r.status_code == 404, r.text
        _ok("밀린 목록 → 내려받기(게이트웨이) → 받음 확인 = 받음 표시, 파일은 드라이브에 남음")

        # 6. 같은 이름은 "이름 (1)" — 평평한 폴더에서 비켜 간다
        r = await _send(c, alice_h, to=pc, frm=phone)
        assert r.status_code == 201 and r.json()["name"] == "photo (1).png", r.text
        dup = r.json()
        _ok("같은 이름은 photo (1).png")

        # 7. 상한 — 파일 1개(BeeMate 상한), 드라이브 할당량
        r = await _send(c, alice_h, to=pc, name="big.bin", payload=b"B" * (64 * 1024 + 1))
        assert r.status_code == 413, r.text
        async with SessionFactory() as s:
            await s.execute(
                text("UPDATE users SET max_storage = storage_used + 100 WHERE id = :id"),
                {"id": alice_id},
            )
            await s.commit()
        r = await _send(c, alice_h, to=pc, name="q.bin", payload=b"q" * 4096)
        assert r.status_code == 413 and "할당량" in r.text, r.text
        async with SessionFactory() as s:
            await s.execute(
                text("UPDATE users SET max_storage = 5368709120 WHERE id = :id"), {"id": alice_id}
            )
            await s.commit()
        _ok("파일 크기 상한·드라이브 할당량 413")

        # 8. 30일 — 안 받은 알림은 안 보이고, purger 가 BeeMate 폴더의 파일을 휴지통으로
        r = await _send(c, alice_h, to=pc, name="old.bin", payload=b"o" * 4096)
        old = r.json()
        r = await _send(c, alice_h, to=pc, name="kept.bin", payload=b"k" * 4096)
        kept = r.json()
        await _backdate(old["id"], days=31)
        await _backdate(kept["id"], days=31)
        r = await c.get(f"/api/beemate/transfers?device_id={pc}", headers=alice_h)
        assert old["id"] not in [t["id"] for t in r.json()], r.text
        r = await c.get(f"/api/beemate/transfers/{old['id']}/content", headers=alice_h)
        assert r.status_code == 404, r.text
        # 사용자가 다른 폴더로 옮긴 파일은 정리 대상이 아니다
        root_id = folder.parent_folder_id  # BeeMate 폴더는 루트 바로 아래
        async with SessionFactory() as s:
            await s.execute(
                text("UPDATE files SET parent_folder_id = :p WHERE id = :id"),
                {"p": root_id, "id": kept["file_id"]},
            )
            await s.commit()
        async with SessionFactory() as s:
            result = await beemate_service.purge_expired(s, storage_service)
        assert result.trashed == 1 and result.deleted == 2, result
        assert (await _file(old["file_id"])).is_deleted  # type: ignore[union-attr]
        assert not (await _file(kept["file_id"])).is_deleted  # type: ignore[union-attr]
        assert not (await _file(dup["file_id"])).is_deleted  # type: ignore[union-attr] — 30일 안 됨
        assert await _row(old["id"]) is None
        _ok("30일 지난 BeeMate 폴더 파일은 휴지통으로(옮긴 파일은 남김), 지난 알림은 삭제")

        # 9. 휴지통에 있는 파일의 알림은 받을 수 없다
        r = await _send(c, alice_h, to=pc, name="trash.bin", payload=b"t" * 10)
        tr = r.json()
        r = await c.post(f"/api/files/{tr['file_id']}/delete", headers=alice_h)
        assert r.status_code in (200, 204), r.text
        r = await c.get(f"/api/beemate/transfers?device_id={pc}", headers=alice_h)
        assert tr["id"] not in [t["id"] for t in r.json()], r.text
        r = await c.get(f"/api/beemate/transfers/{tr['id']}/content", headers=alice_h)
        assert r.status_code == 404, r.text
        _ok("휴지통에 간 파일의 알림은 목록·내려받기에서 빠진다")

        # 10. BeeMate 폴더를 지우면 다음 보내기 때 다시 만든다
        r = await c.post(f"/api/files/{folder_id}/delete", headers=alice_h)
        assert r.status_code in (200, 204), r.text
        r = await _send(c, alice_h, to=pc, name="again.png")
        assert r.status_code == 201, r.text
        new_folder = await _folder_id(alice_id)
        assert new_folder != folder_id
        nf = await _file(new_folder)
        assert nf is not None and nf.name == "BeeMate" and not nf.is_deleted
        _ok("BeeMate 폴더를 휴지통에 넣으면 다음 보내기 때 새로 만든다")

        # 11. 오래 안 쓴 기기 정리 — ★ 는 남기고, 아니면 30일 뒤 지운다
        stale = {"client_id": "meeting-room-1", "name": "회의실", "platform": "web"}
        meeting = (await c.post(dev, headers=alice_h, json=stale)).json()["id"]
        async with SessionFactory() as s:
            await s.execute(
                text(
                    "UPDATE beemate_devices SET last_seen_at = :ts, created_at = :ts "
                    "WHERE id = ANY(:ids)"
                ),
                {"ts": datetime.now(UTC) - timedelta(days=31), "ids": [meeting, laptop]},
            )
            await s.commit()
        async with SessionFactory() as s:
            removed = await beemate_service.purge_stale_devices(s)
        assert removed == 1, removed
        r = await c.get(f"{dev}?all=true", headers=alice_h)
        device_ids = [d["id"] for d in r.json()]
        assert meeting not in device_ids and laptop in device_ids, r.text
        _ok("30일 넘게 안 쓴 기기는 지우고 ★ 기기는 남긴다")

        # 12. 기기 삭제 — 알림만 사라지고 파일은 드라이브에 남는다
        r = await c.delete(f"/api/beemate/devices/{pc}", headers=alice_h)
        assert r.status_code == 204, r.text
        async with SessionFactory() as s:
            left = (
                await s.execute(
                    select(BeemateTransfer.id).where(BeemateTransfer.to_device_id == pc)
                )
            ).scalars().all()
        assert left == [], left
        assert await _file(dup["file_id"]) is not None
        _ok("기기 삭제 → 그 기기 알림 삭제, 파일은 남음")


def main() -> int:
    print("== BeeMate 통합 검증 ==")
    try:
        asyncio.run(scenario())
    except AssertionError as exc:
        print(f"  [FAIL] {exc}", file=sys.stderr)
        return 1
    print("== 전체 통과 ==")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
