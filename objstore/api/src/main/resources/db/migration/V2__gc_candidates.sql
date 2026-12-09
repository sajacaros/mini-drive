-- 쓰레기 수집 후보 (spec/objstore-design.md 9.1절).
-- 아무 세그먼트도 가리키지 않는 것으로 처음 본 시각. 유예 시간이 지나도록 계속 안 쓰여야 지운다.
CREATE TABLE gc_candidates (
    blob_id       UUID        PRIMARY KEY,
    first_seen_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX gc_candidates_first_seen ON gc_candidates (first_seen_at);
