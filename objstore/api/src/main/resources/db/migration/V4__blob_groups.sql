-- 복제 그룹 (spec/objstore-design.md 10.2절). blob 주소 = (그룹, UUID).
-- 3차 전(단일 노드) 데이터는 모두 그룹 1 이다 — 배치 서비스가 그 노드의 그룹 1 을 받아들인다.
ALTER TABLE object_segments ADD COLUMN group_id INT NOT NULL DEFAULT 1;
ALTER TABLE part_segments   ADD COLUMN group_id INT NOT NULL DEFAULT 1;
ALTER TABLE gc_candidates   ADD COLUMN group_id INT NOT NULL DEFAULT 1;
