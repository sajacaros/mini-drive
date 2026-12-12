"""BeeMate 전송을 드라이브 파일로 — BeeMate 폴더, 전송 행은 파일을 가리키는 알림

Revision ID: 0025_beemate_drive
Revises: 0024_beemate_devices_auto
Create Date: 2026-12-13

spec/beemate.md 「드라이브 BeeMate 폴더」. 보낸 파일은 보낸 사람 드라이브의 BeeMate 폴더에 드라이브
파일로 저장되고(할당량 포함, 30일 뒤 휴지통), 전송 행은 그 파일을 받을 기기에 알린 기록이 된다.

옛 전송(오브젝트 키 `beemate/{user}/{id}`)은 거쳐 가는 데이터라 옮기지 않고 지운다 — 남은 오브젝트는
드라이브 파일이 아니라 아무도 가리키지 않는다(받지 않은 것은 어차피 24시간 안에 사라질 것이었다).
"""

from collections.abc import Sequence

import sqlalchemy as sa

from alembic import op

revision: str = "0025_beemate_drive"
down_revision: str | None = "0024_beemate_devices_auto"
branch_labels: str | Sequence[str] | None = None
depends_on: str | Sequence[str] | None = None


def upgrade() -> None:
    op.create_table(
        "beemate_folders",
        sa.Column(
            "user_id",
            sa.BigInteger(),
            sa.ForeignKey("users.id", ondelete="CASCADE"),
            primary_key=True,
        ),
        sa.Column(
            "folder_id",
            sa.BigInteger(),
            sa.ForeignKey("files.id", ondelete="CASCADE"),
            nullable=False,
        ),
    )
    op.execute("DELETE FROM beemate_transfers")
    op.drop_column("beemate_transfers", "object_key")
    op.add_column(
        "beemate_transfers",
        sa.Column(
            "file_id",
            sa.BigInteger(),
            sa.ForeignKey("files.id", ondelete="CASCADE"),
            nullable=False,
        ),
    )
    op.add_column(
        "beemate_transfers", sa.Column("delivered_at", sa.DateTime(timezone=True), nullable=True)
    )
    op.create_index("idx_beemate_transfers_file", "beemate_transfers", ["file_id"])


def downgrade() -> None:
    op.drop_index("idx_beemate_transfers_file", table_name="beemate_transfers")
    op.execute("DELETE FROM beemate_transfers")
    op.drop_column("beemate_transfers", "delivered_at")
    op.drop_column("beemate_transfers", "file_id")
    op.add_column(
        "beemate_transfers",
        sa.Column("object_key", sa.String(500), nullable=False, server_default=""),
    )
    op.alter_column("beemate_transfers", "object_key", server_default=None)
    op.drop_table("beemate_folders")
