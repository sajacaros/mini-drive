-- 버전 관리 (spec/objstore-design.md 4.3절)
ALTER TABLE buckets ADD COLUMN versioning TEXT NOT NULL DEFAULT 'UNVERSIONED';

-- 기존 행은 키마다 'null' 버전 하나뿐이므로 모두 최신이다.
ALTER TABLE objects ADD COLUMN is_latest        BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE objects ADD COLUMN is_delete_marker BOOLEAN NOT NULL DEFAULT FALSE;
-- 삭제 표시에는 내용이 없다.
ALTER TABLE objects ALTER COLUMN etag DROP NOT NULL;
ALTER TABLE objects ALTER COLUMN content_type DROP NOT NULL;

-- 키마다 최신은 하나.
CREATE UNIQUE INDEX objects_one_latest ON objects (bucket_id, object_key) WHERE is_latest;
-- ListObjects: 최신이면서 삭제 표시가 아닌 것만.
CREATE INDEX objects_listing ON objects (bucket_id, object_key) WHERE is_latest AND NOT is_delete_marker;
-- ListObjectVersions: 키 오름차순, 같은 키는 최신순(행 id 내림차순).
CREATE INDEX objects_versions ON objects (bucket_id, object_key, id DESC);
