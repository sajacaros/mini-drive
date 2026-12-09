-- objstore 메타데이터 저장소 (spec/objstore-design.md 4절)
-- 키는 COLLATE "C" 다: S3 목록은 UTF-8 바이트 순서로 정렬되는데, 로캘 콜레이션은 순서가 달라
-- continuation-token 이 꼬인다. "C" 에서는 LIKE 'prefix%' 도 btree 인덱스를 탄다.

CREATE TABLE buckets (
    id         BIGSERIAL PRIMARY KEY,
    name       TEXT        NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE objects (
    id            BIGSERIAL PRIMARY KEY,
    bucket_id     BIGINT      NOT NULL REFERENCES buckets (id) ON DELETE CASCADE,
    object_key    TEXT COLLATE "C" NOT NULL,
    -- 2차(버전)를 위해 미리 둔다. 버전을 끈 버킷은 'null' 한 행만 갖는다(S3 의 null 버전과 같은 표기).
    version_id    TEXT        NOT NULL DEFAULT 'null',
    size          BIGINT      NOT NULL,
    etag          TEXT        NOT NULL,
    content_type  TEXT        NOT NULL,
    user_metadata JSONB       NOT NULL DEFAULT '{}',
    last_modified TIMESTAMPTZ NOT NULL,
    CONSTRAINT objects_key_version UNIQUE (bucket_id, object_key, version_id)
);

-- 객체 데이터 = 세그먼트를 seq 순서대로 이어 붙인 것(3.3절).
CREATE TABLE object_segments (
    object_id   BIGINT NOT NULL REFERENCES objects (id) ON DELETE CASCADE,
    seq         INT    NOT NULL,
    blob_id     UUID   NOT NULL,
    blob_offset BIGINT NOT NULL,
    length      BIGINT NOT NULL,
    PRIMARY KEY (object_id, seq)
);
-- 2차 쓰레기 수집이 "아직 쓰이는 blob" 을 찾을 때 쓴다.
CREATE INDEX object_segments_blob ON object_segments (blob_id);

CREATE TABLE multipart_uploads (
    id            BIGSERIAL PRIMARY KEY,
    upload_id     TEXT        NOT NULL UNIQUE,
    bucket_id     BIGINT      NOT NULL REFERENCES buckets (id) ON DELETE CASCADE,
    object_key    TEXT COLLATE "C" NOT NULL,
    content_type  TEXT        NOT NULL,
    user_metadata JSONB       NOT NULL DEFAULT '{}',
    initiated_at  TIMESTAMPTZ NOT NULL
);

CREATE TABLE multipart_parts (
    id            BIGSERIAL PRIMARY KEY,
    upload_id     BIGINT      NOT NULL REFERENCES multipart_uploads (id) ON DELETE CASCADE,
    part_number   INT         NOT NULL,
    etag          TEXT        NOT NULL,
    size          BIGINT      NOT NULL,
    last_modified TIMESTAMPTZ NOT NULL,
    CONSTRAINT multipart_parts_number UNIQUE (upload_id, part_number)
);

CREATE TABLE part_segments (
    part_id     BIGINT NOT NULL REFERENCES multipart_parts (id) ON DELETE CASCADE,
    seq         INT    NOT NULL,
    blob_id     UUID   NOT NULL,
    blob_offset BIGINT NOT NULL,
    length      BIGINT NOT NULL,
    PRIMARY KEY (part_id, seq)
);
CREATE INDEX part_segments_blob ON part_segments (blob_id);
