"""파일 내용 해시 — 같은 폴더·같은 이름·같은 내용이면 업로드하지 않는다

Revision ID: 0026_content_hash
Revises: 0025_beemate_drive
Create Date: 2026-12-14

files.content_hash / file_versions.content_hash 는 8 MiB 조각 SHA-256 을 한 번 더 해시한 값이다
(app/services/content_hash.py). 기존 행은 NULL 로 두고 `python -m app.cli backfill-content-hash` 로
채운다 — NULL 은 "모름"이라 업로드 때 다르다고 보고 사용자에게 묻는다(잘못 건너뛰지 않는다).

upload_part_digests 는 재개 업로드 파트별 해시다. 파트가 순서 없이 와도 완료 때 합칠 수 있다.
"""

from collections.abc import Sequence

import sqlalchemy as sa

from alembic import op

revision: str = "0026_content_hash"
down_revision: str | None = "0025_beemate_drive"
branch_labels: str | Sequence[str] | None = None
depends_on: str | Sequence[str] | None = None


def upgrade() -> None:
    op.add_column("files", sa.Column("content_hash", sa.String(64), nullable=True))
    op.add_column("file_versions", sa.Column("content_hash", sa.String(64), nullable=True))
    op.create_table(
        "upload_part_digests",
        sa.Column(
            "session_id",
            sa.String(64),
            sa.ForeignKey("upload_sessions.id", ondelete="CASCADE"),
            primary_key=True,
        ),
        sa.Column("part_number", sa.Integer(), primary_key=True),
        sa.Column("digest", sa.String(64), nullable=False),
    )


def downgrade() -> None:
    op.drop_table("upload_part_digests")
    op.drop_column("file_versions", "content_hash")
    op.drop_column("files", "content_hash")
