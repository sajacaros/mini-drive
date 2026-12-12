"""BeeMate — 내 기기끼리 파일 보내기 (spec/beemate.md).

기기 등록·전송(드라이브 BeeMate 폴더에 저장 + 받을 기기에 알림)·수신 목록·받음 확인·정리와,
기기별·사용자별 실시간 채널을 맡는다.

설계 원칙:
  - **소유 판정은 user_id 하나.** 1차 범위는 내 기기끼리라 권한 체계를 새로 만들지 않는다.
    남의 기기·전송은 존재 여부를 흘리지 않도록 전부 404 다.
  - **채널을 기기별로 나눈다.** `file-events` 처럼 한 채널에 싣고 구독자마다 거르는 대신,
    구독 라우트가 기기 소유를 확인하는 것으로 권한 판정을 끝낸다.
  - **보낸 파일은 드라이브 파일이다**(2026-12-13). 보낸 사람 드라이브의 BeeMate 폴더(평평하게,
    같은 이름은 "이름 (1)")에 일반 업로드로 저장된다 — 할당량·썸네일·파일 이벤트를 그대로
    탄다. 전송 행은 그 파일을 받을 기기에 알린 기록이고, 받음 확인은 delivered_at 만 찍는다
    (파일은 남는다). BeeMate 폴더의 파일은 30일(`BEEMATE_RETENTION_DAYS`) 뒤 휴지통으로 간다 —
    그 전에 다른 폴더로 옮기면 남는다.
  - **발행은 fail-open.** Redis 가 죽어도 전송은 저장되고, 받는 쪽은 다음 접속 때 목록으로 받는다.
"""

from __future__ import annotations

import json
import uuid
from collections.abc import AsyncGenerator
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta

import anyio
from fastapi import UploadFile
from redis.asyncio import Redis
from sqlalchemy import Select, delete, func, select, update
from sqlalchemy.exc import IntegrityError
from sqlalchemy.ext.asyncio import AsyncSession

from app.core.config import settings
from app.core.database import SessionFactory
from app.core.logging import get_logger
from app.core.redis import redis_client
from app.models import BeemateDevice, BeemateFolder, BeemateTransfer, File, User
from app.schemas.beemate import DeviceResponse, TransferResponse
from app.services import files as files_service
from app.services.files import FileServiceError, _upload_size
from app.services.storage import StorageService

_log = get_logger("app.beemate")

# 온라인 표시 — 스트림 keepalive(30초)마다 TTL 을 갱신한다. 두 번 놓치면 오프라인.
KEEPALIVE_SECONDS = 30.0
ONLINE_TTL_SECONDS = 75

# 만료 정리 한 배치 — 트랜잭션 크기 제한이며, 한 번 부를 때 배치가 덜 찰 때까지 반복한다.
_PURGE_BATCH = 500


class BeemateError(Exception):
    """BeeMate 조작 실패. HTTP 상태 코드를 함께 전달한다."""

    def __init__(self, status_code: int, detail: str) -> None:
        super().__init__(detail)
        self.status_code = status_code
        self.detail = detail


_DEVICE_NOT_FOUND = BeemateError(404, "기기를 찾을 수 없습니다.")
_TRANSFER_NOT_FOUND = BeemateError(404, "전송을 찾을 수 없거나 만료되었습니다.")


def events_channel(device_id: int) -> str:
    return f"beemate:events:{device_id}"


def online_key(device_id: int) -> str:
    return f"beemate:online:{device_id}"


def user_channel(user_id: int) -> str:
    """사용자의 모든 기기 스트림이 함께 듣는 채널 — 기기 목록·켜짐이 바뀌었다는 신호(`devices`)."""
    return f"beemate:user:{user_id}"


BEEMATE_FOLDER_NAME = "BeeMate"


def _retention() -> timedelta:
    return timedelta(days=settings.beemate_retention_days)


def expiry_cutoff(now: datetime | None = None) -> datetime:
    """이 시각보다 먼저 만들어진 전송은 만료, BeeMate 폴더 파일은 휴지통 대상이다."""
    return (now or datetime.now(UTC)) - _retention()


def to_transfer_response(transfer: BeemateTransfer) -> TransferResponse:
    return TransferResponse(
        id=transfer.id,
        to_device_id=transfer.to_device_id,
        from_device_id=transfer.from_device_id,
        name=transfer.name,
        mime_type=transfer.mime_type,
        size=transfer.size,
        created_at=transfer.created_at,
        expires_at=transfer.created_at + _retention(),
        file_id=transfer.file_id,
    )


# --- 기기 -------------------------------------------------------------------


async def get_own_device(
    session: AsyncSession, user: User, device_id: int
) -> BeemateDevice:
    device = await session.get(BeemateDevice, device_id)
    if device is None or device.user_id != user.id:
        raise _DEVICE_NOT_FOUND
    return device


async def _online_flags(redis: Redis, device_ids: list[int]) -> list[bool]:
    if not device_ids:
        return []
    try:
        values = await redis.mget([online_key(i) for i in device_ids])
    except Exception:  # noqa: BLE001 - 온라인 표시는 부가 정보라 Redis 장애로 목록을 막지 않는다
        _log.warning("beemate_online_lookup_failed")
        return [False] * len(device_ids)
    return [v is not None for v in values]


def _device_response(device: BeemateDevice, online: bool) -> DeviceResponse:
    return DeviceResponse(
        id=device.id,
        name=device.name,
        platform=device.platform,
        is_favorite=device.is_favorite,
        is_hidden=device.is_hidden,
        created_at=device.created_at,
        last_seen_at=device.last_seen_at,
        online=online,
    )


def sort_devices(devices: list[DeviceResponse]) -> list[DeviceResponse]:
    """즐겨찾기 → 켜진 기기 → 나머지. 같은 무리 안에서는 등록 순.

    즐겨찾기는 꺼져 있어도 맨 위다 — 사용자가 고른 자리라 접속 상태로 흔들리면 안 된다.
    즐겨찾기끼리는 켜진 것을 앞에 둔다.
    """
    return sorted(
        devices,
        key=lambda d: (not d.is_favorite, not d.online, d.created_at, d.id),
    )


async def list_devices(
    session: AsyncSession, redis: Redis, user: User, *, all_devices: bool = False
) -> list[DeviceResponse]:
    """내 기기. 기본은 **보낼 곳 목록** — 즐겨찾기(꺼져 있어도) + 지금 켜진 기기, 숨김 제외.

    드라이브는 어디서든 접속하므로 한 번 열어 본 PC 가 전부 기기로 남는다. 그것을 다 보여 주면
    고르기 어렵다. 그래서 사용자가 고른 기기(★)와 지금 받을 수 있는 기기만 내놓는다.
    관리 화면은 all_devices 로 전부 본다.
    """
    rows = (
        await session.execute(select(BeemateDevice).where(BeemateDevice.user_id == user.id))
    ).scalars().all()
    flags = await _online_flags(redis, [d.id for d in rows])
    devices = [_device_response(d, f) for d, f in zip(rows, flags, strict=True)]
    if not all_devices:
        devices = [d for d in devices if not d.is_hidden and (d.is_favorite or d.online)]
    return sort_devices(devices)


async def register_device(
    session: AsyncSession, user: User, client_id: str, name: str, platform: str
) -> BeemateDevice:
    """client_id 로 기기를 찾고, 없으면 만든다(upsert). 있으면 이름을 덮어쓰지 않는다.

    사용자가 바꾼 이름을 다음 접속이 브라우저 기본 이름으로 되돌리면 안 되기 때문이다.
    같은 client_id 로 동시에 두 번 붙으면(탭 두 개가 거의 동시에 열림) 한쪽이 유일 인덱스에
    걸리고, 그쪽은 먼저 만들어진 행을 다시 읽어 쓴다.
    """
    found = await _find_by_client(session, user.id, client_id)
    if found is not None:
        return found
    count = await session.scalar(
        select(func.count()).select_from(BeemateDevice).where(BeemateDevice.user_id == user.id)
    )
    if (count or 0) >= settings.beemate_max_devices:
        raise BeemateError(
            409,
            f"기기는 {settings.beemate_max_devices}대까지 등록됩니다. "
            "BeeMate 기기 관리에서 쓰지 않는 기기를 지워 주세요.",
        )
    device = BeemateDevice(user_id=user.id, client_id=client_id, name=name, platform=platform)
    session.add(device)
    try:
        await session.commit()
    except IntegrityError:
        await session.rollback()
        found = await _find_by_client(session, user.id, client_id)
        if found is None:
            raise
        return found
    await session.refresh(device)
    await publish_devices(user.id)
    return device


async def _find_by_client(
    session: AsyncSession, user_id: int, client_id: str
) -> BeemateDevice | None:
    return (
        await session.execute(
            select(BeemateDevice).where(
                BeemateDevice.user_id == user_id, BeemateDevice.client_id == client_id
            )
        )
    ).scalar_one_or_none()


async def register_device_response(
    session: AsyncSession, redis: Redis, user: User, client_id: str, name: str, platform: str
) -> DeviceResponse:
    device = await register_device(session, user, client_id, name, platform)
    [online] = await _online_flags(redis, [device.id])
    return _device_response(device, online)


async def update_device(
    session: AsyncSession,
    redis: Redis,
    user: User,
    device_id: int,
    *,
    name: str | None = None,
    is_favorite: bool | None = None,
    is_hidden: bool | None = None,
) -> DeviceResponse:
    device = await get_own_device(session, user, device_id)
    if name is not None:
        device.name = name
    if is_favorite is not None:
        device.is_favorite = is_favorite
    if is_hidden is not None:
        device.is_hidden = is_hidden
    await session.commit()
    await session.refresh(device)
    await publish_devices(user.id)
    [online] = await _online_flags(redis, [device.id])
    return _device_response(device, online)


async def delete_device(
    session: AsyncSession, storage: StorageService, user: User, device_id: int
) -> None:
    """기기를 지운다. 그 기기로 가던 알림은 CASCADE 로 사라진다.

    파일은 드라이브 BeeMate 폴더에 남는다.
    """
    device = await get_own_device(session, user, device_id)
    await session.delete(device)
    await session.commit()
    await publish_devices(user.id)


async def mark_seen(device_id: int) -> None:
    """스트림 연결 시각을 남긴다. 짧은 세션을 따로 연다(요청 세션은 스트림 전에 놓아준다)."""
    async with SessionFactory() as session:
        device = await session.get(BeemateDevice, device_id)
        if device is not None:
            device.last_seen_at = datetime.now(UTC)
            await session.commit()


# --- 전송 -------------------------------------------------------------------


async def ensure_folder(session: AsyncSession, user: User) -> int:
    """사용자의 BeeMate 폴더 id.

    없거나 휴지통에 있으면 루트 아래에 다시 만든다(이름이 파일로 막혀 있으면 "BeeMate (1)").
    루트에 같은 이름의 폴더가 이미 있으면 그것을 쓴다.
    """
    row = await session.get(BeemateFolder, user.id)
    if row is not None:
        folder = await session.get(File, row.folder_id)
        if (
            folder is not None
            and folder.is_folder
            and not folder.is_deleted
            and folder.user_id == user.id
        ):
            return folder.id
    root = await files_service.get_root_folder(session, user.id)
    folder_id: int | None = None
    for i in range(50):
        name = BEEMATE_FOLDER_NAME if i == 0 else f"{BEEMATE_FOLDER_NAME} ({i})"
        existing = await files_service._lookup_child(session, root.id, name)
        if existing is not None:
            if existing.is_folder:
                folder_id = existing.id
                break
            continue
        try:
            folder_id = (await files_service.create_folder(session, user, name, root.id)).id
            break
        except FileServiceError as exc:
            if exc.status_code != 409:
                raise BeemateError(exc.status_code, exc.detail) from exc
            raced = await files_service._lookup_child(session, root.id, name)  # 동시 생성 경합
            if raced is not None and raced.is_folder:
                folder_id = raced.id
                break
    if folder_id is None:
        raise BeemateError(500, "BeeMate 폴더를 만들지 못했습니다.")
    row = await session.get(BeemateFolder, user.id)
    if row is None:
        session.add(BeemateFolder(user_id=user.id, folder_id=folder_id))
    else:
        row.folder_id = folder_id
    try:
        await session.commit()
    except IntegrityError:
        await session.rollback()  # 동시에 다른 요청이 매핑을 넣었다 — 그 값을 쓴다
        await files_service.revive(session, user)
        row = await session.get(BeemateFolder, user.id)
        if row is None:
            raise
        return row.folder_id
    return folder_id


async def _free_name(session: AsyncSession, folder_id: int, name: str) -> str:
    """폴더 안에서 비어 있는 이름 — "photo.jpg" 가 있으면 "photo (1).jpg"."""
    dot = name.rfind(".")
    stem, ext = (name[:dot], name[dot:]) if dot > 0 else (name, "")
    for i in range(1000):
        candidate = name if i == 0 else f"{stem} ({i}){ext}"
        if len(candidate) > 255:
            candidate = f"{stem[: 255 - len(ext) - 8]} ({i}){ext}"
        if await files_service._lookup_child(session, folder_id, candidate) is None:
            return candidate
    return f"{stem} ({datetime.now(UTC).timestamp():.0f}){ext}"


async def create_transfer(
    session: AsyncSession,
    storage: StorageService,
    user: User,
    upload: UploadFile,
    to_device_id: int,
    from_device_id: int | None,
) -> TransferResponse:
    """보내기 = 보낸 사람 드라이브의 BeeMate 폴더에 업로드(할당량 포함) + 받을 기기에 알림.

    저장은 드라이브 일반 업로드(`files.upload_file`)를 그대로 쓴다 — 할당량 선점·스토리지·
    버전·썸네일·파일 이벤트가 같다. 같은 이름이 있으면 "이름 (1)" 로 비켜 가고, 그 사이
    경합(409)이면 다음 이름으로.
    """
    to_device = await get_own_device(session, user, to_device_id)
    if from_device_id is not None:
        await get_own_device(session, user, from_device_id)
    to_device_id = to_device.id

    size = _upload_size(upload)
    if size > settings.beemate_max_file_bytes:
        limit_mib = settings.beemate_max_file_bytes // (1024 * 1024)
        raise BeemateError(
            413, f"파일이 너무 큽니다({limit_mib} MiB 까지). 큰 파일은 드라이브에 올려 주세요."
        )

    folder_id = await ensure_folder(session, user)
    name = (upload.filename or "untitled").strip() or "untitled"
    name = name.replace("/", "_").replace("\\", "_")[:255]
    file: File | None = None
    for attempt in range(5):
        upload.filename = await _free_name(session, folder_id, name)
        try:
            file = await files_service.upload_file(session, storage, user, upload, folder_id)
            break
        except FileServiceError as exc:
            await files_service.revive(session, user)
            if exc.status_code == 409 and attempt < 4:
                continue
            raise BeemateError(exc.status_code, exc.detail) from exc
    assert file is not None

    transfer = BeemateTransfer(
        user_id=user.id,
        to_device_id=to_device_id,
        from_device_id=from_device_id,
        file_id=file.id,
        name=file.name,
        mime_type=(file.mime_type or "application/octet-stream")[:100],
        size=file.size,
    )
    session.add(transfer)
    await session.commit()
    await session.refresh(transfer)

    response = to_transfer_response(transfer)
    await publish_transfer(response)
    return response


def _pending_query() -> Select[tuple[BeemateTransfer]]:
    """아직 안 받았고, 만료 전이고, 파일이 휴지통에 있지 않은 전송."""
    return (
        select(BeemateTransfer)
        .join(File, File.id == BeemateTransfer.file_id)
        .where(
            BeemateTransfer.delivered_at.is_(None),
            BeemateTransfer.created_at > expiry_cutoff(),
            File.is_deleted.is_(False),
        )
    )


async def list_pending(
    session: AsyncSession, user: User, device_id: int
) -> list[TransferResponse]:
    device = await get_own_device(session, user, device_id)
    rows = (
        await session.execute(
            _pending_query()
            .where(BeemateTransfer.to_device_id == device.id)
            .order_by(BeemateTransfer.created_at, BeemateTransfer.id)
        )
    ).scalars().all()
    return [to_transfer_response(t) for t in rows]


async def get_own_transfer(
    session: AsyncSession, user: User, transfer_id: int
) -> BeemateTransfer:
    transfer = await session.get(BeemateTransfer, transfer_id)
    if (
        transfer is None
        or transfer.user_id != user.id
        or transfer.created_at <= expiry_cutoff()
    ):
        raise _TRANSFER_NOT_FOUND
    return transfer


async def prepare_content(
    session: AsyncSession, storage: StorageService, user: User, transfer_id: int
) -> tuple[str, str, str]:
    """게이트웨이 다운로드 준비 — (internal_redirect, filename, mime).

    드라이브 파일을 그대로 내준다.
    """
    transfer = await get_own_transfer(session, user, transfer_id)
    file = await session.get(File, transfer.file_id)
    if file is None or file.is_deleted or file.user_id != user.id:
        raise BeemateError(404, "드라이브에서 지워진 파일입니다.")
    presigned = await storage.presign_get_async(file.file_key)
    return storage.to_internal_redirect(presigned), file.name, file.mime_type or transfer.mime_type


async def delete_transfer(
    session: AsyncSession, storage: StorageService, user: User, transfer_id: int
) -> None:
    """받음 확인 — delivered_at 을 찍는다.

    파일은 드라이브 BeeMate 폴더에 남는다. 두 번 불러도 같다.
    """
    transfer = await session.get(BeemateTransfer, transfer_id)
    if transfer is None or transfer.user_id != user.id:
        raise _TRANSFER_NOT_FOUND
    if transfer.delivered_at is None:
        transfer.delivered_at = datetime.now(UTC)
        await session.commit()


# --- 정리 --------------------------------------------------------------------


@dataclass
class PurgeResult:
    # 오래된 전송 알림 행
    deleted: int = 0
    # BeeMate 폴더에서 휴지통으로 보낸 파일
    trashed: int = 0
    failed: int = 0
    # 오래 안 쓴 기기 정리 몫(purger 회차에서만 채운다).
    devices_removed: int = 0


async def purge_expired(
    session: AsyncSession,
    storage: StorageService | None = None,
    *,
    user_id: int | None = None,
    now: datetime | None = None,
) -> PurgeResult:
    """BeeMate 폴더(바로 아래)의 30일 지난 파일을 휴지통으로, 30일 지난 전송 알림 행을 지운다.

    휴지통에 간 파일은 드라이브 휴지통 보존 기간 뒤 영구 삭제되고(그때 남은 알림 행도
    CASCADE), 그 전에는 휴지통에서 되살릴 수 있다. 하위 폴더는 건드리지 않는다
    — 사용자가 만든 것이다.
    """
    cutoff = expiry_cutoff(now)
    result = PurgeResult()
    folders = select(BeemateFolder.folder_id)
    if user_id is not None:
        folders = folders.where(BeemateFolder.user_id == user_id)
    trashed = await session.execute(
        update(File)
        .where(
            File.parent_folder_id.in_(folders),
            File.is_folder.is_(False),
            File.is_deleted.is_(False),
            File.created_at <= cutoff,
        )
        .values(is_deleted=True, deleted_at=func.now())
        .returning(File.id)
    )
    result.trashed = len(trashed.all())
    stmt = delete(BeemateTransfer).where(BeemateTransfer.created_at <= cutoff)
    if user_id is not None:
        stmt = stmt.where(BeemateTransfer.user_id == user_id)
    result.deleted = (await session.execute(stmt)).rowcount or 0  # type: ignore[attr-defined]
    await session.commit()
    return result


async def purge_stale_devices(
    session: AsyncSession, storage: StorageService | None = None, *, now: datetime | None = None
) -> int:
    """오래 안 쓴 기기를 지운다 — 즐겨찾기가 아니고 BEEMATE_DEVICE_STALE_DAYS 동안 접속이 없는 것.

    아무 PC 에서나 한 번 열어 본 브라우저가 관리 목록에 끝없이 쌓이지 않게 한다. 즐겨찾기는
    사용자가 고른 것이라 오래 꺼져 있어도 남긴다. 그 기기로 가던 알림은 CASCADE — 파일은
    드라이브에 남는다.
    """
    cutoff = (now or datetime.now(UTC)) - timedelta(days=settings.beemate_device_stale_days)
    seen = func.coalesce(BeemateDevice.last_seen_at, BeemateDevice.created_at)
    result = await session.execute(
        delete(BeemateDevice)
        .where(BeemateDevice.is_favorite.is_(False), seen < cutoff)
        .returning(BeemateDevice.id, BeemateDevice.user_id)
    )
    rows = result.all()
    await session.commit()
    for uid in {r.user_id for r in rows}:
        await publish_devices(uid)
    return len(rows)


# --- 실시간 ------------------------------------------------------------------


# 스트림에 싣는 것은 "가져갈 것이 생겼다"는 신호뿐이다. 내용(파일명·크기)은 싣지 않는다 —
# 받는 쪽은 신호를 받으면 목록을 당겨 간다(pull). 그래야 실시간 경로와 다시 켜졌을 때의 경로가
# 하나로 같고, 신호를 놓쳐도 다음 신호나 재접속 때 빠짐없이 받는다.
PENDING_SIGNAL = json.dumps({"type": "pending"})


async def publish_transfer(transfer: TransferResponse) -> None:
    """받을 기기의 채널로 "새 전송 있음" 신호를 보낸다 (fail-open)."""
    try:
        await redis_client.publish(events_channel(transfer.to_device_id), PENDING_SIGNAL)
    except Exception:  # noqa: BLE001 - 발행 실패가 전송 저장을 되돌리면 안 된다
        _log.warning("beemate_publish_failed", transfer_id=transfer.id)


# 기기 목록·켜짐이 바뀌면 그 사용자의 모든 스트림에 알린다
# — 보내는 쪽이 "지금 접속 중" 을 바로 본다.
DEVICES_SIGNAL = json.dumps({"type": "devices"})


async def publish_devices(user_id: int) -> None:
    """기기 등록·수정·삭제, 스트림 접속·끊김 때 (fail-open — 받는 쪽은 주기 갱신으로도 맞춘다)."""
    try:
        await redis_client.publish(user_channel(user_id), DEVICES_SIGNAL)
    except Exception:  # noqa: BLE001
        _log.warning("beemate_devices_publish_failed", user_id=user_id)


async def _touch_online(device_id: int, token: str) -> None:
    try:
        await redis_client.set(online_key(device_id), token, ex=ONLINE_TTL_SECONDS)
    except Exception:  # noqa: BLE001 - 온라인 표시는 부가 정보
        pass


async def _clear_online(device_id: int, token: str) -> None:
    """이 연결이 세운 켜짐 표시만 지운다.

    재접속이 겹치면(새 연결이 먼저 붙고 옛 연결이 늦게 끝남) 옛 연결이 새 연결의 표시를 지워
    30초 동안 꺼짐으로 보이던 것을 막는다.
    """
    try:
        current = await redis_client.get(online_key(device_id))
        if isinstance(current, bytes):
            current = current.decode()
        if current == token:
            await redis_client.delete(online_key(device_id))
    except Exception:  # noqa: BLE001
        pass


async def subscribe_device_events(device_id: int, user_id: int) -> AsyncGenerator[str, None]:
    """기기 하나의 SSE 스트림. 소유 확인은 라우트가 끝냈다.

    구독을 마친 뒤 `: connected` 와 `hello`(이 연결의 기기 id)를 보낸다. 클라이언트는 hello 를
    받은 **뒤에** 밀린 목록을 당겨야 그 사이 전송을 놓치지 않는다(spec/beemate.md 「접속 순서」).
    이후 프레임은 `{"type":"pending"}`(이 기기로 새 전송) 과 `{"type":"devices"}`(내 기기
    목록·켜짐이 바뀜 — 다시 읽으면 된다). 붙을 때와 끊길 때 이 사용자의 다른 기기에
    `devices` 를 알린다.
    """
    token = uuid.uuid4().hex
    pubsub = redis_client.pubsub()
    await pubsub.subscribe(events_channel(device_id), user_channel(user_id))
    await _touch_online(device_id, token)
    await publish_devices(user_id)
    try:
        yield ": connected\n\n"
        yield f"data: {json.dumps({'type': 'hello', 'device_id': device_id})}\n\n"
        while True:
            message = await pubsub.get_message(
                ignore_subscribe_messages=True, timeout=KEEPALIVE_SECONDS
            )
            await _touch_online(device_id, token)
            if message is None:
                yield ": ping\n\n"
                continue
            data = message.get("data")
            if isinstance(data, bytes):
                data = data.decode("utf-8", "replace")
            if not isinstance(data, str):
                continue
            try:
                json.loads(data)
            except ValueError:
                continue
            yield f"data: {data}\n\n"
    finally:
        # 클라이언트가 끊으면 Starlette 가 이 생성기를 취소한다. 취소된 범위 안의 await 는 바로 다시
        # 취소되므로, 가리지(shield) 않으면 켜짐 표시 지우기·devices 알림이 돌지 않아 75초(TTL) 동안
        # 켜짐으로 남았다. 정리는 끝까지 돌게 한다.
        with anyio.CancelScope(shield=True):
            await _clear_online(device_id, token)
            await publish_devices(user_id)
            try:
                await pubsub.unsubscribe(events_channel(device_id), user_channel(user_id))
                await pubsub.aclose()  # type: ignore[no-untyped-call]
            except Exception:  # noqa: BLE001 - 정리 실패는 무시(연결은 어차피 종료)
                pass
