"""beemate_devices / beemate_transfers / beemate_folders — 내 기기끼리 파일 보내기
(spec/beemate.md).

보낸 파일은 보낸 사람 드라이브의 BeeMate 폴더에 **드라이브 파일로** 저장된다(2026-12-13 변경
— 할당량에 포함, 30일 뒤 휴지통). 전송 행은 "이 파일을 저 기기에 알렸다"는 알림이고, 받으면
지우지 않고 delivered_at 을 찍는다.
"""

from __future__ import annotations

from datetime import datetime

from sqlalchemy import BigInteger, Boolean, DateTime, ForeignKey, Index, String, func, text
from sqlalchemy.orm import Mapped, mapped_column

from app.core.database import Base


class BeemateDevice(Base):
    """사용자의 기기 하나(폰 앱 설치 1건, 또는 PC 브라우저 1개).

    등록 화면이 없다 — 클라이언트가 처음 붙을 때 스스로 만든 client_id 로 서버가 찾아 쓰거나
    만든다(upsert). 새로고침·재연결에도 같은 기기로 남게 하는 이름표가 client_id 다.
    """

    __tablename__ = "beemate_devices"

    id: Mapped[int] = mapped_column(BigInteger, primary_key=True)
    user_id: Mapped[int] = mapped_column(
        BigInteger, ForeignKey("users.id", ondelete="CASCADE"), nullable=False
    )
    # 클라이언트가 만든 고유 id(브라우저 localStorage, 앱 설치별). 사용자 안에서 유일하다.
    client_id: Mapped[str] = mapped_column(String(64), nullable=False)
    name: Mapped[str] = mapped_column(String(100), nullable=False)
    # 'android' | 'ios' | 'web' (schemas.beemate.Platform). native enum 미사용(VARCHAR).
    platform: Mapped[str] = mapped_column(String(20), nullable=False)
    # 즐겨찾기 — 켜져 있든 꺼져 있든 목록 맨 위.
    is_favorite: Mapped[bool] = mapped_column(
        Boolean, nullable=False, server_default=text("false")
    )
    # 숨김 — 보낼 곳 목록에서 뺀다(관리 목록에는 남는다).
    is_hidden: Mapped[bool] = mapped_column(
        Boolean, nullable=False, server_default=text("false")
    )
    created_at: Mapped[datetime] = mapped_column(
        DateTime(timezone=True), nullable=False, server_default=func.now()
    )
    # 이벤트 스트림에 마지막으로 붙은 시각. 온라인 여부는 Redis 키로 따로 판단한다.
    last_seen_at: Mapped[datetime | None] = mapped_column(
        DateTime(timezone=True), nullable=True
    )

    __table_args__ = (
        Index("uq_beemate_devices_client", "user_id", "client_id", unique=True),
    )


class BeemateTransfer(Base):
    """BeeMate 폴더의 파일 하나를 기기 하나에 알린 것.

    받으면 delivered_at 을 찍는다(파일은 드라이브에 남는다).
    """

    __tablename__ = "beemate_transfers"

    id: Mapped[int] = mapped_column(BigInteger, primary_key=True)
    user_id: Mapped[int] = mapped_column(
        BigInteger, ForeignKey("users.id", ondelete="CASCADE"), nullable=False
    )
    to_device_id: Mapped[int] = mapped_column(
        BigInteger, ForeignKey("beemate_devices.id", ondelete="CASCADE"), nullable=False
    )
    # 표시용. 보낸 기기를 지워도 전송은 받을 수 있어야 하므로 SET NULL.
    from_device_id: Mapped[int | None] = mapped_column(
        BigInteger, ForeignKey("beemate_devices.id", ondelete="SET NULL"), nullable=True
    )
    # 드라이브 파일 — 영구 삭제되면 알림도 의미가 없어 CASCADE.
    # 휴지통에 있는 동안은 받을 수 없다(조회 조건).
    file_id: Mapped[int] = mapped_column(
        BigInteger, ForeignKey("files.id", ondelete="CASCADE"), nullable=False
    )
    name: Mapped[str] = mapped_column(String(255), nullable=False)
    mime_type: Mapped[str] = mapped_column(String(100), nullable=False)
    size: Mapped[int] = mapped_column(BigInteger, nullable=False)
    created_at: Mapped[datetime] = mapped_column(
        DateTime(timezone=True), nullable=False, server_default=func.now()
    )
    # 받는 쪽이 받음 확인을 보낸 시각. NULL 이면 아직 안 받은 것.
    delivered_at: Mapped[datetime | None] = mapped_column(DateTime(timezone=True), nullable=True)

    __table_args__ = (
        # 수신 목록(기기별)과 만료 정리(시각순)가 두 주 조회다.
        Index("idx_beemate_transfers_device", "to_device_id", "created_at"),
        Index("idx_beemate_transfers_created", "created_at"),
        Index("idx_beemate_transfers_file", "file_id"),
    )


class BeemateFolder(Base):
    """사용자의 BeeMate 폴더(드라이브 루트 아래 "BeeMate").

    이름을 바꾸거나 옮겨도 이 행이 가리키는 폴더를 쓴다. 폴더가 영구 삭제되면 행도 지워지고
    (CASCADE), 휴지통에 있으면 다음 보내기 때 새로 만든다.
    """

    __tablename__ = "beemate_folders"

    user_id: Mapped[int] = mapped_column(
        BigInteger, ForeignKey("users.id", ondelete="CASCADE"), primary_key=True
    )
    folder_id: Mapped[int] = mapped_column(
        BigInteger, ForeignKey("files.id", ondelete="CASCADE"), nullable=False
    )
