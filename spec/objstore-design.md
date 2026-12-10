# objstore — 직접 만드는 S3 호환 객체 저장소 (설계)

> 상태: **1차 구현 완료** (2026-12-09) · 브랜치 `feat/objstore` · 결과는 8절
> 근거: 『가상 면접 사례로 배우는 대규모 시스템 설계 기초 2』 9장 "S3 유사 객체 저장소"
> (정리 노트: `~/workspace/study/sysdesign-2-notes-sajacaros/ch09/대규모2_ch09.html`)

## 0. 왜, 그리고 무엇을 지키나

- 목적은 두 가지다. 9장 설계를 직접 구현해 보며 배우는 것, 그리고 Mini Drive 의 `objectStorage`(현재 RustFS 1.0.6)를 실제로 대체하는 것.
- **데이터 전제**: 원본은 OneDrive 에서 관리한다(사용자 합의). 그래서 Mini Drive 저장소의 데이터는 잃어도 되고, 별도 백업은 두지 않는다. Mini Drive 가 원본이 되는 시점이 오면 이 전제를 다시 검토한다.
- **규모**: 1차 오픈 때 사용자 약 30명. 동시 업로드가 몇 건씩 겹치는 수준을 기준으로 잡는다.
- **불변 조건 하나: S3 호환.** Mini Drive 백엔드(`backend/app/services/storage.py`, boto3)와 nginx `/_s3/` 는 고치지 않는다. compose 에서 이미지만 바꿔 끼우고, 언제든 RustFS 로 되돌릴 수 있어야 한다.

## 1. 구현 범위 — Mini Drive 가 실제로 쓰는 S3 API

`storage.py` 와 운영 도구(rclone)가 부르는 것만 만든다. 나머지 S3 API 는 `501 NotImplemented`.

| S3 동작 | HTTP | 호출처 | 비고 |
|---|---|---|---|
| HeadBucket | `HEAD /{b}` | `/health`, `bucket_exists` | 없으면 404 |
| CreateBucket | `PUT /{b}` | `ensure_bucket`, 초기화 | 이미 있으면 `BucketAlreadyOwnedByYou` |
| ListObjectsV2 | `GET /{b}?list-type=2` | `list_keys` | prefix, delimiter, continuation-token, start-after, encoding-type=url |
| ListObjects(v1) | `GET /{b}` | rclone(`scripts/backup.sh`) | marker·NextMarker. rclone 의 "Other" 공급자 기본값이라 구현 중에 추가 |
| PutObject | `PUT /{b}/{k}` | `put`(10 MiB 이하) | Content-Type, `x-amz-meta-*` 저장 |
| GetObject | `GET /{b}/{k}` | `get`, presigned(nginx) | **Range 필수**(텍스트 앞부분 미리보기, 동영상 탐색) |
| HeadObject | `HEAD /{b}/{k}` | `stat` | 본문 없는 404 |
| DeleteObject | `DELETE /{b}/{k}` | `delete` | 없어도 204 |
| DeleteObjects | `POST /{b}?delete` | `delete_many` | Quiet 모드, 1000개 상한 |
| CopyObject | `PUT /{b}/{k}` + `x-amz-copy-source` | `copy`(버전 스냅샷) | 5 GiB 미만 |
| UploadPartCopy | `PUT ...?partNumber&uploadId` + copy-source | `copy`(5 GiB 이상) | 파일 상한이 10 GiB 라 필요 |
| CreateMultipartUpload | `POST /{b}/{k}?uploads` | `create_multipart`, boto3 관리형 업로드 | |
| UploadPart | `PUT /{b}/{k}?partNumber&uploadId` | `upload_part`(8 MiB), 관리형 업로드(10 MiB) | 같은 번호 재업로드는 덮어쓰기 |
| ListParts | `GET /{b}/{k}?uploadId` | `list_parts`(재개 업로드) | part-number-marker 를 **제대로** 지킨다 |
| CompleteMultipartUpload | `POST /{b}/{k}?uploadId` | `complete_multipart` | ETag 검증, 오름차순 검증 |
| AbortMultipartUpload | `DELETE /{b}/{k}?uploadId` | `abort_multipart` | |
| 헬스체크 | `GET /health` | compose healthcheck | 인증 없음 |

인증은 **AWS SigV4** 두 형태를 모두 검증한다.
- 헤더 서명(`Authorization: AWS4-HMAC-SHA256 ...`) — 백엔드 boto3 호출.
- 쿼리 서명(`X-Amz-Signature`, 만료 검사) — nginx 가 프록시하는 presigned GET.

자격 증명은 환경 변수의 키 쌍 하나(`S3_ACCESS_KEY`/`S3_SECRET_KEY`)뿐이다. IAM·버킷 정책은 만들지 않는다(9장의 IAM 상자는 "키 한 쌍 = 관리자"로 축소).

RustFS 에서 겪은 함정은 우리 쪽에서 재현하지 않는다.
- Host 대소문자: 서명 검증에 쓰는 Host 는 **받은 그대로** 쓴다(정규화하지 않음). 결과적으로 boto3 가 서명한 값과 일치한다.
- `X-Real-IP`·`Forwarded` 헤더가 붙어도 거절하지 않는다(서명된 헤더 목록에 없는 헤더는 무시).

## 2. 구조 — 9장 그림 4 대응

```
 boto3 ───▶ ┌─ API 서비스 (Spring Boot, compose: objectStorage) ─┐
 nginx ───▶ │ SigV4 검증 · S3 요청 해석 · XML 응답/오류          │──▶ PostgreSQL `objstore` DB
 (presign)  │ 메타데이터 읽기·쓰기                                │    (메타데이터 저장소, 기존 db 컨테이너)
            └───────────────┬────────────────────────────────────┘
                            │ 내부 HTTP (blob 단위: PUT / GET+Range / DELETE)
            ┌───────────────▼────────── 데이터 노드 (Go, compose: objstore-datanode) ─┐
            │ volumes/*.dat (이어 쓰기) + data.db (SQLite, object_mapping)             │
            └──────────────────────────────────────────────────────────────────────────┘
```

- **언어 분담** — 교재 그림 4의 역할 분담을 그대로 따른다.
  - API 서비스 = **Spring Boot 4.x, JDK 25**(LTS). 상태가 없고, 요청 해석과 규칙이 대부분이다. Spring MVC + 가상 스레드(`spring.threads.virtual.enabled=true`)로 블로킹 스트리밍 코드를 단순하게 쓴다 — JDK 24부터 `synchronized` 가 가상 스레드를 고정(pinning)하지 않아 라이브러리 내부 잠금 걱정이 줄었다. 빌드는 Gradle(Kotlin DSL), 스키마는 Flyway, 조회는 Spring JDBC(`JdbcClient`), PG 드라이버는 pgjdbc + HikariCP. 이미지는 `eclipse-temurin:25-jre`.
  - 데이터 노드 = **Go**. 바이트·파일·동시성을 다루는 쪽이라 Go 가 맞다(MinIO·SeaweedFS 도 Go). 표준 `net/http`, SQLite 는 cgo 가 필요 없는 `modernc.org/sqlite`, 이미지는 정적 바이너리 + distroless.
  - 적합성 테스트는 **Python boto3** 로 쓴다. Mini Drive 가 실제로 쓰는 클라이언트라 가장 정직한 검증이다.
  - 버전은 착수 시점의 최신 안정판으로 고정하고 `objstore/README.md` 에 적는다.

- **저장소를 둘로 나눈 이유**
  - 메타데이터 → **PostgreSQL**. 교재에서 메타데이터 저장소는 별도 DB 서비스이고, 4차의 샤딩·목록 조회 실험도 PG 가 현실적이다. 이미 운영 중인 PG 라 백업·모니터링·`psql` 조회를 그대로 쓴다. 단 Mini Drive 의 `minidrive` DB 가 아니라 **같은 컨테이너의 별도 DB `objstore`** 를 쓴다 — 앱 DB 초기화(통합 테스트의 create_all 등)가 저장소 메타데이터를 건드리지 않게 한다.
  - object_mapping → **노드 로컬 SQLite**. 교재 권고 그대로다. 이 표는 그 노드 안에서만 쓰이므로 볼륨 파일과 같은 디스크에 두어 같이 옮기고 같이 복구한다. 3차에서 데이터 노드가 여러 개가 되어도 노드마다 파일 하나면 된다.
  - 두 저장소는 한 트랜잭션으로 묶이지 않는다. 그래서 순서를 고정한다(데이터 먼저, 메타데이터 나중 → 4절).

- 교재처럼 **메타데이터(바뀜)와 데이터(안 바뀜)를 나눈다.** 데이터 저장소는 객체 이름을 모르고 blob ID(UUID)로만 일한다.
- 데이터 노드는 **1차부터 별도 컨테이너**다(1차는 1개). 3차에서는 노드 수를 늘리고 배치 서비스·복제만 붙이면 된다.
- S3 요청은 같은 경로에서 쿼리 조합(`?uploads`, `?uploadId`, `?delete`, `?list-type=2` …)으로 갈리므로, 경로 매핑 대신 컨트롤러 하나에서 직접 분기한다.
- 위치: 저장소 루트 `objstore/api/`(Gradle), `objstore/datanode/`(Go 모듈), `objstore/conformance/`(pytest + boto3).

### 2.1 내부 프로토콜 (API 서비스 ↔ 데이터 노드)

데이터 노드는 객체·버킷을 모르고 blob 만 안다. 인증은 내부 네트워크 + 공유 토큰 헤더(`X-Objstore-Token`) 하나.

| 요청 | 동작 |
|---|---|
| `PUT /blobs` (본문 스트림, `Content-Length` 필수) | 저장 후 `201 {"blob_id","size","crc32"}` |
| `GET /blobs/{id}` (`Range` 선택) | 200/206 스트림. 없으면 404 |
| `DELETE /blobs/{id}` | 삭제 표시. 없어도 204 |
| `GET /health` | 볼륨 디렉터리 쓰기 가능·SQLite 열림 확인 |

- API 서비스는 클라이언트 본문을 받으면서 **MD5(ETag)·SHA256(서명 검증)** 을 계산해 그대로 데이터 노드로 흘려보낸다. 데이터 노드는 **CRC32** 를 계산한다.
- SHA256 이 서명과 맞지 않거나 업로드가 중간에 끊기면 메타데이터를 쓰지 않고 `DELETE /blobs/{id}` 를 보낸다(실패해도 고아 blob 은 GC 몫).

## 3. 데이터 저장소 (9장 "데이터 저장소" 절)

### 3.1 볼륨 파일 — 작은 객체를 큰 파일 끝에 이어 붙인다

- `volumes/{volume_id:08d}.dat`. 쓰기 가능한 볼륨은 한 번에 하나(교재의 "읽기·쓰기 파일"). 크기가 `VOLUME_MAX`(기본 1 GiB)를 넘으면 **봉인**(읽기 전용)하고 새 볼륨을 연다.
  → **3-5 에서 쓰기 볼륨 N개**(기본: 코어 2개까지는 코어 수, 그 위는 ⌈log2 코어 수⌉ — 데이터 노드에 cpus 2 → 2개)로 바꿨다. 고르기·봉인 규칙은 11.2절.
- 한 blob 의 디스크 형식(needle):

  ```
  magic(4) | blob_id(16) | length(8) | data(length) | crc32(4) | padding → 8바이트 정렬
  ```

  헤더에 blob_id 를 넣어 두면 `data.db` 를 잃어도 볼륨을 처음부터 읽어 매핑을 다시 만들 수 있다(복구 명령 `datanode rebuild-index`).
  형식은 v1(위) → v2(3-1, 그룹) → **v3(3-5, 소거 코드 조각 정보)** 로 늘었고 옛 형식도 그대로 읽는다(11.1절).
- 쓰기는 직렬이다(볼륨당 잠금 하나). 교재가 짚은 "코어가 많을수록 쓰기가 막힌다" 문제는 1차에선 받아들이고, 2차에서 쓰기 볼륨을 N개로 늘려 비교 측정한다.
  → **3-5 에서 구현·측정**: 동시 쓰기 4 이상에서 처리량이 약 2배(11.3절).
- 잠금을 오래 쥐지 않도록 데이터 노드는 본문을 먼저 임시 파일로 받는다(8 MiB 이하는 메모리). 받으면서 CRC32 를 계산하고, 다 받은 뒤 잠금을 잡고 이어 붙인 다음 `fsync` 하고 매핑을 커밋한다.

### 3.2 object_mapping (data.db, SQLite)

| 컬럼 | 설명 |
|---|---|
| blob_id | UUID (PK) |
| volume_id | 들어 있는 볼륨 |
| offset | 볼륨 안 시작 위치(needle 헤더 기준) |
| length | 데이터 바이트 수 |
| crc32 | 체크섬 |
| deleted_at | 삭제 표시(2차 GC 가 사용) |

교재 결론대로 읽기가 많으니 B+트리(SQLite)를 쓴다. 노트에 적은 "실제 S3 는 LSM(ShardStore)" 토론거리는 2차 측정 항목으로 남긴다.

### 3.3 객체 = blob 조각의 목록

객체 데이터는 blob 하나가 아니라 **세그먼트 목록**으로 표현한다.

```
segment = (blob_id, blob_offset, length)   # 객체 바이트 = 세그먼트를 순서대로 이어 붙인 것
```

이렇게 하면 비싼 동작들이 메타데이터 조작으로 바뀐다.
- **CompleteMultipartUpload** = 파트 blob 들을 순서대로 세그먼트로 적는 일. 교재는 "재조립에 몇 분"이라 했지만 바이트를 옮기지 않는다(노트의 "실제로는 메타데이터 한 줄"과 같은 결론).
- **CopyObject / UploadPartCopy** = 원본 세그먼트(또는 그 범위)를 복사하는 일. 버전 스냅샷이 디스크를 더 쓰지 않는다.
- 대가: blob 을 여러 객체가 공유하므로 **삭제가 곧 공간 회수가 아니다.** 회수는 2차의 GC 가 "어느 객체도 가리키지 않는 blob"을 찾아서 한다.

### 3.4 읽기

- API 서비스가 객체의 세그먼트 목록과 요청 Range 를 맞춰 "어느 blob 의 어디부터 몇 바이트"로 나누고, 세그먼트마다 데이터 노드에 `GET /blobs/{id}` + Range 를 보내 이어서 흘려보낸다. 세그먼트 경계를 넘는 Range 도 이렇게 처리된다.
- 데이터 노드는 `ReadAt`(pread) 으로 읽어 스트리밍한다.
- 체크섬: blob 을 **처음부터 끝까지** 읽는 경우에만 CRC 를 검증하고, 불일치면 응답을 끊고 로그를 남긴다(이미 보낸 헤더는 되돌릴 수 없으므로). 부분 읽기의 손상은 2차 스크러버가 잡는다.

## 4. 메타데이터 저장소 (9장 "메타데이터 저장소" 절)

PostgreSQL 의 `objstore` DB. API 서비스가 소유하고 스키마는 Flyway 로 관리한다. 교재의 버킷·객체 표를 그대로 옮기되, 다음 단계(버전)를 위해 처음부터 `version_id` 를 둔다.

```sql
buckets(bucket_id PK, name UNIQUE, created_at)

objects(
  bucket_id, key TEXT COLLATE "C", version_id,  -- 1차는 버전 끔: version_id = 'null' 한 행만
  size, etag, content_type, user_meta JSONB, created_at,
  is_latest, is_delete_marker,
  PRIMARY KEY (bucket_id, key, version_id)
)
object_segments(bucket_id, key, version_id, seq, blob_id, blob_offset, length)

multipart_uploads(upload_id PK, bucket_id, key, content_type, user_meta, created_at)
multipart_parts(upload_id, part_number, blob_id, size, etag, created_at,
                PRIMARY KEY (upload_id, part_number))
```

- **키 정렬은 바이트 순서**: S3 목록은 UTF-8 바이트 순으로 정렬된다. PG 기본 콜레이션(로캘 순)을 쓰면 순서가 달라지고 continuation-token 이 꼬이므로 `key` 를 `COLLATE "C"` 로 선언한다.
- **목록 조회**: `(bucket_id, key)` 인덱스로 `key > :start_after AND key >= :prefix AND key < :prefix_다음값` 범위를 1000개씩 읽는다(LIKE 대신 범위 조건이라 인덱스를 탄다). continuation-token 은 마지막 키를 base64 로 감싼 값. 교재가 다룬 "샤딩하면 목록 조회가 어려워진다" 문제는 단일 DB 라 1차엔 없다 — 4차 토론 항목.
- **쓰기 순서**: 교재대로 데이터 먼저(SQLite·볼륨 fsync), 메타데이터 나중(PG 커밋). 그 사이에 죽으면 고아 blob 이 남고, 2차 GC 가 치운다. 반대 순서는 "메타데이터는 있는데 데이터가 없는" 객체를 만들므로 쓰지 않는다.
- **같은 키 동시 PUT**: 마지막 커밋이 이긴다(S3 시맨틱). 덮어쓰기는 `INSERT ... ON CONFLICT DO UPDATE` 한 문장으로 하고, 밀려난 세그먼트의 blob 은 GC 몫이다.
- ETag: 단일 PUT 은 본문 MD5(hex). 멀티파트는 `md5(파트 MD5 바이너리 이어 붙임)-파트수` — S3 와 같은 규칙이라 boto3 가 이상하게 여기지 않는다.
- 멀티파트 규칙: 파트 번호 1~10,000, 마지막을 뺀 파트는 5 MiB 이상(`EntityTooSmall`). Mini Drive 파트는 8 MiB / 10 MiB 라 통과한다.

## 5. Mini Drive 에 끼우기

- compose 서비스 이름·호스트는 그대로 `objectStorage` / `objectstorage:9000`. 백엔드·nginx 설정은 손대지 않는다.
- **2026-12-09 갱신: objstore 가 기본이 됐다.** 아래 override 내용은 `docker-compose.yml`·`deploy/docker-compose.deploy.yml` 에 합쳤고 override 파일은 지웠다. RustFS 로 되돌리려면 git 이력(11ee492 이전)을 본다.
- (당시) `docker-compose.objstore.yml`(override)이 `objectStorage` 를 API 서비스 빌드로 바꾸고, `objstore-datanode`(볼륨 `objstore_data`)를 더하고, `objectStorage-init` 을 API 이미지의 init 모드(`--objstore.init` 으로 기동해 할 일을 하고 종료)로 바꾼다. init 은 ① `objstore` DB 가 없으면 만들고(PG 초기화 스크립트는 빈 볼륨에서만 돌기 때문에 앱이 직접 한다) ② 스키마를 맞추고 ③ 버킷을 만든다.
- API 서비스는 `db`·`objstore-datanode` 에 `depends_on: service_healthy` 를 걸고, 자기 `/health` 에서 둘 다 확인한다. 접속 정보는 기존 `POSTGRES_USER`/`POSTGRES_PASSWORD` 를 쓰고 DB 이름만 `OBJSTORE_DB`(기본 `objstore`)로 다르게 한다.
  ```
  docker compose -f docker-compose.yml -f docker-compose.objstore.yml up -d
  ```
  override 없이 띄우면 RustFS 그대로다. 둘 다 써 보다가 하나로 정리한다.
- 데이터 노드 볼륨 이름은 `objstore_data` 로 따로 둔다(RustFS 의 `object_storage_data` 와 섞지 않는다).
- 데이터 이전: 원본이 OneDrive 라 비워도 되지만, **rclone 으로 RustFS → objstore 한 번 복사**해 본다. 실데이터로 ListObjectsV2·PutObject·멀티파트를 돌려 보는 좋은 검증이다. DB 의 키가 그대로 유지되므로 Mini Drive 는 바로 이어서 동작한다.

## 6. 단계와 완료 조건

### 1차 — 단일 노드로 RustFS 대체 (이 문서의 범위)
- 1~5절 전부.
- **완료 조건**
  1. 단위 테스트 — 데이터 노드(Go `testing`): needle 형식, 동시 PUT, rebuild-index, 꼬리 손상 복구. API 서비스(JUnit + Testcontainers PG): SigV4(AWS SDK v2 가 만든 헤더 서명·presign 을 검증), Range→세그먼트 분할, ETag 규칙.
  1-1. 적합성 테스트(pytest + boto3): 1절 표의 각 API 를 Mini Drive 와 같은 클라이언트 설정으로 직접 호출.
  2. Mini Drive 통합 테스트 전체 통과 — 격리 스택(`-p minidrive-test`) + objstore override.
  3. 동시성: 업로드 10건 + Range 다운로드 20건을 동시에 돌려도 오류 없이 끝나고, 결과 바이트가 원본 MD5 와 일치(30명 규모 기준).
  4. 게이트웨이 curl 검증: 다운로드, 공유 링크 다운로드, 동영상 Range 요청(206), 텍스트 미리보기, 재개 업로드 중단·재개, 버전 복원.
  5. rclone 으로 RustFS → objstore 복사 후 개수·크기 일치.
- **안 하는 것**: 버전(S3 버저닝), GC, 복제, 소거 코드, 성능 튜닝.

### 2차 — 버전과 쓰레기 수집 (9장 "객체 버전", "쓰레기 수집")
- 버킷 버저닝 켜기·끄기, `versionId` 로 조회, 삭제 표시(delete marker). Mini Drive 는 앱 레벨 버전을 쓰므로 학습용이다.
- GC: 표시(살아 있는 세그먼트가 가리키는 blob 집합) → 정리(나머지 blob 에 deleted_at 표시) → 압축(쓰레기 비율이 높은 봉인 볼륨의 살아 있는 needle 을 새 볼륨으로 옮기고 매핑 교체, 옛 볼륨 삭제).
- 오래된 미완료 멀티파트 정리, CRC 스크러버.
- 측정: 쓰기 볼륨 1개 대 N개 처리량, SQLite 매핑 대 LSM(예: 메모리 맵 인덱스) 읽기 지연.
  → 쓰기 볼륨 1 대 N 은 3-5 에서 했다(11.3절). SQLite 대 LSM 은 남았다.

### 3차 — 분산과 내구성 (9장 "데이터 내구성", 그림 9~12)
- 데이터 노드를 3~6개로 늘리고, 배치 서비스(하트비트로 노드 상태 관리, 가상 클러스터 맵), 3중 복제(주 노드가 받아 부 노드로 복제), 노드 장애 시 재복제.
- 이어서 소거 코드(4+2)를 직접 구현(GF(2⁸) 리드-솔로몬)해 복제와 저장 효율·복구 비용을 비교한다.

### 4차 (선택) — 메타데이터 확장 토론
- PG 를 여러 개 띄워 `hash(bucket_id, key)` 샤딩을 실험하고, 샤딩 때문에 어려워진 목록 조회를 교재 방식(샤드별 조회 후 병합 / 목록 전용 비정규화 표)으로 풀어 본다.

## 7. 위험과 대응

| 위험 | 대응 |
|---|---|
| SigV4 세부(정규화 규칙, 빈 쿼리값, 경로 인코딩) 불일치로 403 | botocore 가 만든 요청을 테스트 픽스처로 써서 같은 정규 요청을 만들었는지 비교 |
| boto3 가 aws-chunked(스트리밍 서명) 로 보내는 경우 | Mini Drive 설정(`request_checksum_calculation=when_required`, http)에선 쓰지 않는다. 오면 `NotImplemented` 로 분명히 거절 |
| 바이트가 두 번 지나감(API → 데이터 노드) | 교재 구조 그대로의 비용. 같은 도커 네트워크라 30명 규모에선 문제 아님 — 6절 동시성 조건으로 확인 |
| JVM 메모리 | `-XX:MaxRAMPercentage` 로 상한을 두고 compose 에 메모리 제한. 스트리밍만 하므로 힙에 본문을 올리지 않는다 |
| 언어 셋(Java·Go·Python) 관리 부담 | 각자 독립 빌드(Dockerfile 멀티 스테이지)라 로컬엔 docker 만 있으면 된다 |
| 볼륨 쓰기 잠금 대기 | 본문을 먼저 임시 파일로 받고 잠금은 "이어 붙이기 + fsync" 동안만 쥔다. 파트 상한이 10 MiB 라 잠금 시간은 디스크 쓰기 수십 ms 수준 |
| PG 장애 = 저장소 장애 | Mini Drive 자체가 이미 같은 PG 에 의존하므로 새로 늘어나는 장애 지점은 아니다 |
| 버그로 데이터 손상 | 원본은 OneDrive. RustFS 로 되돌리는 override 제거 한 줄 + DB 키 기준 재업로드 |
| 볼륨 파일 꼬리 손상(쓰기 도중 강제 종료) | 기동 시 쓰기 볼륨 끝을 검사해 매핑에 없는 꼬리를 잘라 낸다 |

## 8. 1차 구현 결과 (2026-12-09)

### 구조

```
objstore/
  datanode/   Go 1.27 — internal/store(needle·볼륨·SQLite 매핑·rebuild), internal/server(HTTP)
  api/        Spring Boot 4.2 · JDK 25 — 헥사고날
    domain/        순수 Java: bucket·object(Segments, ETag, ByteRange)·multipart(MultipartAssembly)·listing(ListingBuilder)
    application/   port/in(유스케이스) · port/out(BucketRepository·ObjectRepository·MultipartRepository·BlobStore) · service
    adapter/in/s3  SigV4·라우팅·XML·오류 매핑      adapter/in/web  /health
    adapter/out/persistence  JPA + Flyway          adapter/out/datanode  RestClient(JDK HttpClient)
  scripts/gateway-smoke.sh   nginx /_s3/ 경로 스모크
docker-compose.yml           objectStorage = objstore 가 기본(처음엔 docker-compose.objstore.yml override 였다)
```

헥사고날을 고른 이유: 3차(데이터 노드 여러 개·배치·복제)와 4차(메타데이터 샤딩)에서 바뀌는 곳이 정확히
아웃바운드 어댑터 두 개다. 통합 테스트가 `BlobStore` 포트 뒤에 메모리 구현을 끼워 돌아가는 것으로 경계를 확인했다.

### 완료 조건 결과

| 조건 | 결과 |
|---|---|
| 1. 단위 테스트 | datanode `go test -race` 전부 통과. API 46개(도메인 단위 + BlobWriter + AWS SDK v2 로 실제 PG 위 서버를 두드리는 통합 14개) |
| 2. Mini Drive 통합 테스트 | LLM 을 쓰지 않는 17종 전부 통과(files·flow·versions·resumable·batch·preview·shares·trash·move·permissions·groups·drive_ux·breadcrumb·boards·beemate·setup·admin). chat·wiki_* 는 사내 vLLM 이 필요해 제외 |
| 3. 동시성 | 업로드 10건(4건은 10 MiB 초과 → 멀티파트) + Range 다운로드 20건 동시 → 10/10, 20/20 바이트 일치 |
| 4. 게이트웨이 | `gateway-smoke.sh` 11/11 — 다운로드·25 MiB 멀티파트·파트 경계 넘는 Range 206·If-None-Match 304·티켓·공유 링크·버전 다운로드/복원·`/_s3/` 직접 접근 차단 |
| 5. rclone 이전 | RustFS → objstore `rclone copy` 후 `rclone check --download` 0 differences, objstore → 로컬 되받기 원본과 동일 |

### 설계와 달라진 것

- **체크섬은 CRC32C**(CPU 가속). 설계 초안은 CRC32.
- **ListObjects v1 추가**(위 1절 표). rclone 이 v2 를 쓰게 설정하는 대신 서버가 받는다 — backup.sh 를 그대로 둔다.
- **aws-chunked(스트리밍 서명)는 받지 않는다**(501). boto3(Mini Drive 설정)·rclone 은 쓰지 않는다. AWS SDK for Java v2 는
  평문 HTTP 에서 기본으로 쓰므로 `chunkedEncodingEnabled(false)` 가 필요하다.
- **objectStorage-init 은 psql 로 `objstore` DB 만 만든다.** 스키마(Flyway)와 기본 버킷은 API 서비스가 기동할 때 맞춘다.
- **복사 파트의 ETag** 는 내용 MD5 가 아니라 (원본 ETag, 범위)에서 파생한 값이다(바이트를 읽지 않으므로). 완료 요청 대조에만 쓰인다.

### 알려진 한계 (2차 대상)

- ~~**공간 회수 없음.**~~ → 9절에서 해결(2차). 덮어쓰기·삭제·완료되지 않은 멀티파트가 남긴 blob 은 그대로 쌓인다. 복사가 blob 을 공유하므로 즉시 지울 수 없고,
  표시-정리 GC(유예 기간 포함)가 필요하다. 원본이 OneDrive 라 당장 문제는 아니지만 디스크 사용량을 지켜본다.
- 오래된 미완료 멀티파트 업로드 정리, CRC 스크러버.
- 버킷 하위 리소스(?acl, ?versioning …)·ListBuckets·DeleteBucket 미지원(501).

## 9. 2차 — 쓰레기 수집과 압축 (9장 "쓰레기 수집")

교재의 정리: 지운 객체·덮어쓴 객체·실패한 업로드·완료된 멀티파트의 남은 파트가 공간을 차지한다.
표시(mark) → 정리(sweep) → 압축(compaction) 으로 회수한다. 우리 구조에선 일이 두 곳으로 나뉜다.

| 단계 | 어디서 | 하는 일 |
|---|---|---|
| 표시·정리 | API 서비스(메타데이터를 아는 쪽) | 어느 세그먼트도 가리키지 않는 blob 을 찾아 데이터 노드에 삭제 표시를 요청 |
| 압축 | 데이터 노드(볼륨을 아는 쪽) | 쓰레기 비율이 높은 봉인 볼륨의 살아 있는 needle 을 쓰기 볼륨으로 옮기고 옛 파일을 지운다 |

### 9.1 표시·정리 — "안 쓰인 지 충분히 오래된" blob 만 지운다

"지금 아무도 안 가리킨다"만으로 지우면 위험하다.
- 업로드 중: blob 은 저장됐는데 메타데이터 커밋 전(수 ms)
- 복사: 원본 세그먼트를 읽은 트랜잭션이 커밋되기 전에 원본이 지워짐
- 읽기: head 로 세그먼트를 잡은 뒤 스트리밍하는 동안 객체가 덮어써짐

그래서 **후보 표(`gc_candidates`, PG)** 에 "처음 안 쓰인 것으로 본 시각"을 적고, 다음 실행에서
`유예 시간(기본 24h)` 이 지났는데 **여전히** 안 쓰이면 그때 지운다. 그 사이 다시 쓰이게 된 blob 은 후보에서 빠진다.

```
매 실행(기본 1h, 여러 API 인스턴스 중 하나만 — pg advisory lock):
  데이터 노드의 살아 있는 blob 을 id 순으로 1000개씩 (생성된 지 유예 시간이 안 된 것은 제외)
    → PG 의 object_segments ∪ part_segments 에 없는 것 = 안 쓰임
    → 후보 표에 없으면 넣고(첫 관측 시각), 다시 쓰이는 후보는 뺀다
  후보 중 첫 관측 + 유예 시간 < 지금 → 한 번 더 안 쓰임 확인 → 데이터 노드 DELETE → 후보에서 뺀다
```

### 9.2 압축 — 볼륨 파일 참조 수를 세서 읽는 중인 파일은 지우지 않는다

- 봉인 볼륨마다 쓰레기 비율 = 1 − (살아 있는 needle 크기 합 / 볼륨 크기). 기준(기본 0.5) 이상이면 대상.
- 살아 있는 needle 을 통째로(헤더·데이터·CRC) 쓰기 볼륨 끝에 복사 → fsync → 매핑의 (볼륨, 위치)만 바꾼다.
  blob id 는 그대로라 API 서비스·PG 는 압축을 모른다.
- 옛 볼륨은 "은퇴" 표시. 그 파일을 읽고 있는 요청이 모두 끝나면(참조 수 0) 닫고 지운다.
- 중간에 죽으면: 매핑 커밋 전 꼬리는 기동 시 잘리고(기존 규칙), 은퇴 처리 전이면 다음 압축이 다시 한다.
  볼륨 행은 지웠는데 파일이 남았으면 기동 시 지운다.
- 데이터 노드가 스스로 주기 실행(기본 1h)하고, 수동 실행 `POST /compact` 도 둔다.

### 9.3 구현 결과 (2026-12-09, `feat/objstore-gc`)

- API: `GarbageCollectionService`(애플리케이션) ← 포트 `BlobReferences`·`GarbageCandidates`·`ExclusiveRunner`(PG advisory lock)·`BlobStore.list`.
  주기 실행(`OBJSTORE_GC_INTERVAL` 1h, `OBJSTORE_GC_GRACE` 24h), 수동 실행 `POST /_objstore/gc`(SigV4, `_` 가 들어가 버킷 경로와 겹치지 않음).
  Flyway V2 `gc_candidates`.
- 데이터 노드: `GET /blobs`, `POST /compact`, `GET /stats`, 주기 압축(`DATANODE_COMPACT_INTERVAL` 1h, `DATANODE_COMPACT_MIN_GARBAGE` 0.5).
- 테스트: 수집 규칙은 포트 뒤를 모두 메모리로 바꾼 단위 테스트(유예·부활·표시와 정리 사이 경합·잠금), 실제 PG 통합 테스트(덮어쓰기·삭제·복사 공유·
  진행 중/중단 멀티파트·잠금), 데이터 노드는 압축 중 읽기·쓰기 동시성(-race)·고아 파일 정리.
- E2E(compose, 유예 0·볼륨 16 MiB): 객체 30개(90 MiB) 중 10개 삭제·10개 덮어쓰기 → 수집 2회로 blob 20개 삭제 →
  압축으로 **100 MiB → 40 MiB**(살아 있는 데이터와 같음), 남은 객체 20개 바이트 일치. 게이트웨이 스모크·Mini Drive 통합 6종 재통과.

### 9.4 끝나지 않은 멀티파트 업로드 만료 (`feat/objstore-multipart-expiry`)

진행 중인 업로드의 파트는 `part_segments` 가 가리키므로 쓰레기 수집이 건드리지 않는다. 버려진 업로드가 남기는
공간은 업로드 자체를 중단해야 회수된다(S3 수명 주기의 AbortIncompleteMultipartUpload).
- 시작한 지 `OBJSTORE_MULTIPART_EXPIRE_AFTER`(기본 7d) 가 지난 업로드를 중단한다. Mini Drive 는 재개 세션을 24h 뒤 스스로
  abort 하므로 이건 그 정리가 실패했을 때의 안전망이다.
- 정비 스케줄러가 **업로드 만료 → 쓰레기 수집** 순서로 돈다. 수동 실행 `POST /_objstore/expire-uploads`.

### 9.5 스크러버 (`feat/objstore-scrubber`)

읽기 경로는 blob 을 **처음부터 끝까지** 읽을 때만 CRC 를 확인한다(3.4절). 아무도 읽지 않는 데이터나 Range 로만 읽히는 데이터의
손상(비트 썩음·잘린 파일)은 스크러버만 찾는다.
- 살아 있는 needle 마다 헤더(magic·blob id·길이)·데이터 CRC·저장된 CRC 를 확인한다. 기본 24h 마다, 50 MiB/s 이하로
  (`DATANODE_SCRUB_INTERVAL`·`DATANODE_SCRUB_RATE_MB`), 수동 실행 `POST /scrub`.
- 손상이면 `corrupt_at` 을 적고 그 blob 은 **내주지 않는다**(500) — 잘못된 바이트를 정상처럼 보내지 않는다. `GET /stats` 의 `corrupt_blobs`.
- 파일이 짧아 못 읽은 것만 손상으로 친다. 그 밖의 I/O 오류는 스크럽을 멈춘다(일시적 오류로 멀쩡한 blob 을 영영 못 읽게 만들지 않으려고).
- 단일 노드라 고칠 수는 없다 — 원본(OneDrive)에서 다시 올린다. 3차 복제가 생기면 다른 사본으로 고친다.
- `data.db` 에 `PRAGMA user_version` 마이그레이션을 들였다(1번: `corrupt_at`). 운영 중인 data.db 는 기동하면서 따라온다.

### 9.6 버전 관리 (9장 "객체 버전", `feat/objstore-versioning`)

Mini Drive 는 앱 레벨 버전을 쓰고 버킷 버전은 끈 채로 둔다 — 학습용이다. 끈 버킷의 동작은 1차와 같아야 한다.

| 버킷 상태 | PUT | DELETE (versionId 없이) |
|---|---|---|
| 꺼짐(기본) | `null` 버전을 바꾼다 | `null` 버전을 지운다 |
| 켜짐 | 새 버전 id | 새 **삭제 표시**(delete marker)를 최신으로 |
| 일시 중지 | `null` 버전을 바꾼다(다른 버전은 남는다) | `null` id 의 삭제 표시 |

- 버킷 상태는 꺼짐 → 켜짐 ↔ 일시 중지. 한 번 켜면 꺼짐으로 돌아갈 수 없다(S3 와 같음).
- 메타데이터: `objects` 에 `is_latest`·`is_delete_marker`. 키마다 최신은 하나(부분 유니크 인덱스). 같은 키 쓰기는 지금처럼
  advisory lock 으로 직렬화하고, 새 버전을 넣으면서 이전 최신의 표시를 내린다. `null` 버전을 바꿀 때는 지우고 새로 넣어
  행 id 순서 = 버전 순서가 되게 한다(버전 목록을 최신순으로 줄 때 쓴다).
- 최신이 삭제 표시면 GET 은 404(`x-amz-delete-marker: true`), 삭제 표시를 versionId 로 GET 하면 405. 특정 버전 삭제
  (`?versionId=`)는 영구 삭제이고, 최신을 지우면 그다음 버전이 최신이 된다 — 삭제 표시를 지우면 객체가 "되살아난다".
- API: PutBucketVersioning·GetBucketVersioning(`?versioning`), ListObjectVersions(`?versions`, prefix·key-marker·version-id-marker),
  GET·HEAD·DELETE·복사 원본의 `versionId`, 응답 헤더 `x-amz-version-id`·`x-amz-delete-marker`.
- 쓰레기 수집은 손대지 않는다 — 옛 버전도 세그먼트가 있으니 살아 있는 데이터로 친다.
- 결과: Flyway V3. 도메인 `VersioningRules`(위 표)·`ObjectVersion = StoredObject | DeleteMarker`, 읽기 규칙은 `ObjectVersions` 한 곳.
  AWS SDK 로 켜기·일시 중지, 덮어쓰기 이력, 삭제 표시·되살리기, 영구 삭제와 최신 승계, 버전 목록 이어 읽기, 버전 지정 복사·일괄 삭제를 확인(테스트 66개).
  **V2 → V3 제자리 업그레이드**를 compose 로 재현해 기존 객체 목록·내용이 그대로인 것과 Mini Drive 통합 17종 통과를 확인했다.
  버전 목록의 delimiter 는 지원하지 않는다(501).

## 10. 3차 — 분산과 내구성 (9장 "데이터 내구성", 그림 9~12)

### 10.1 구성 — 교재의 상자와 우리 구현

| 교재 | 우리 | 비고 |
|---|---|---|
| 데이터 라우팅 서비스 | API 서비스의 `BlobStore` 어댑터 | 이미 상태가 없다. 클러스터 맵을 캐시하고 노드를 고른다 |
| 배치 서비스(placement) | **새 서비스 `objstore-placement`(Go)** | 노드 하트비트·가상 클러스터 맵·복제 그룹 관리. 상태는 자체 SQLite |
| 데이터 노드(주·부) | `objstore-datanode` × N | 주 노드가 받아 부 노드로 복제 |

배치 서비스는 한 대다. 교재는 Paxos/Raft 로 5~7대를 묶으라고 하지만 여기서는 단일 장애점으로 남기고 적어 둔다
(배치 서비스가 죽어도 API 가 캐시한 클러스터 맵으로 **읽기는 계속된다**, 쓰기 그룹 배정·복구만 멈춘다).

### 10.2 복제 그룹 — blob 주소에 그룹을 넣는다

교재는 객체 UUID 를 주·부 데이터 노드 묶음에 대응시킨다. 대응 방법으로 결정적 해싱(CRUSH 류) 대신
**복제 그룹(replica group)** 을 쓴다(SeaweedFS 의 논리 볼륨과 같은 생각).
- 그룹 = 서로 다른 장애 도메인(zone)의 데이터 노드 3개. 그룹마다 id 가 있다.
- **blob 주소 = (그룹 id, blob UUID)**. 세그먼트에 그룹 id 를 적는다(Flyway V4, 기존 데이터는 그룹 1).
  위치를 찾으려면 그룹 id → 노드 목록만 알면 되므로 blob 마다 위치를 기록할 필요가 없고, 노드가 바뀌어도
  메타데이터를 고치지 않는다(그룹 구성원만 바뀐다).
- 데이터 노드의 매핑에도 그룹을 적고, needle 헤더에도 넣는다(**needle 형식 v2**, 매직 `OBJ2`. 옛 `OBJN` 도 읽는다) —
  매핑을 다시 만들 때 그룹을 잃지 않게.

### 10.3 쓰기·읽기·삭제

- 쓰기: API → 배치 서비스 `POST /assign` → 쓸 수 있는(구성원 모두 건강한) 그룹 → 주 노드에 PUT(부 노드 주소 동봉)
  → 주 노드가 스풀한 본문을 자기 볼륨에 쓰고 **부 노드 둘에 병렬로 같은 id 로 복제** → 모두 성공해야 응답.
  하나라도 실패하면 주 노드가 자기 사본을 지우고 실패를 돌려주고, API 는 다른 그룹으로 한 번 더 시도한다.
  (교재의 "모든 사본 확인 후 응답" = 강한 일관성. 지연과 맞바꾼다.)
- 읽기: 세그먼트의 그룹 → 클러스터 맵 → 동기화된 구성원 중 하나에서 읽고, 실패하면 다음 구성원.
- 삭제: 그룹 구성원 모두에 삭제 표시(최선 노력). 쓰레기 수집은 그룹마다 한 구성원에서 목록을 읽는다.

### 10.4 장애와 복구 (3-2)

- 데이터 노드는 5초마다 하트비트(노드 id·주소·zone·용량·보유 그룹). 30초 없으면 다운.
- 다운 노드가 든 그룹 → 같은 zone 이 아닌 건강한 노드로 대체 구성원을 정하고, 그 노드가 살아 있는 구성원에서
  그룹의 blob 을 끌어와 채운다(re-replication). 다 채울 때까지 그 구성원은 읽기 대상이 아니고 그룹은 쓰기 배정에서 빠진다.
- 대체된 뒤 돌아온 노드에는 "이 그룹은 이제 네 것이 아니다"를 하트비트 응답으로 알려 그 그룹 blob 을 지우게 한다.
- 기존 단일 노드 데이터의 이전도 같은 기제다: 그룹 1 = {기존 노드, 새 노드 2개} 로 만들면 새 노드들이 복구로 채운다.

### 10.5 소거 코드 (3-3)

- 4+2 리드-솔로몬(GF(2⁸))을 직접 구현한다. blob 을 연속된 4조각으로 나누고(줄무늬 없음) 같은 위치의 바이트마다
  패리티 2개를 만든다 → 6노드 그룹. 데이터 조각이 성하면 Range 읽기가 조각에서 바로 된다. 둘까지 잃어도 복원.
- 저장 효율 1.5배(복제 3배) — 교재 표 그대로 측정해 비교한다.

### 10.6 단계

| 단계 | 브랜치 | 내용 |
|---|---|---|
| 3-1 | `feat/objstore-placement` | 배치 서비스, 하트비트, 복제 그룹, 주→부 복제 쓰기, 그룹 주소, 읽기 장애 넘김, needle v2 |
| 3-2 | `feat/objstore-repair` | 다운 감지, 재복제, 돌아온 노드 정리, 단일 노드 → 3중 복제 이전 |
| 3-3 | `feat/objstore-erasure` | 4+2 소거 코드, 효율·복구 비용 비교 |
| 3-4 | `feat/objstore-wide-ec` | 그룹마다 부호(k+m), 8+4 그룹, 노드 14개, 소거 코드 그룹 대체 |
| 3-5 | `feat/objstore-store-v3` | needle v3, 쓰기 볼륨 N개(11절) |
| 3-6 | `feat/objstore-rebalance` | 그룹 쏠림 재균형 = 계획된 대체(12절) |
| 3-7 | `feat/objstore-read-suspect` | 읽기 실패도 배치 서비스에 의심으로 알림 — 확인 탐침(13절) |

### 10.7 3-1 결과 (`feat/objstore-placement`)

- compose: `objstore-placement` + `objstore-datanode-1..4`(zone a~d), 그룹 4개 = 노드 4개 중 3개 조합 전부(주 노드가 돈다).
  1번 노드는 기존 볼륨(`objstore_data`)을 그대로 쓴다. 클러스터 토큰은 기존 `OBJSTORE_DATANODE_TOKEN` 을 쓴다.
- 확인: 모든 blob 이 정확히 자기 그룹의 세 노드에 있다(26개 × 3). Mini Drive 통합 17종·게이트웨이 스모크가 클러스터 위에서 통과.
- **노드 장애**: dn1(그룹 4개 중 3개의 구성원)을 멈춰도 읽기는 곧바로 다음 구성원으로 넘어간다(배치 서비스가 알기 전에도).
  쓰기는 하트비트 시간 초과(15s)를 기다리지 않도록 **빠른 실패 보고**를 더했다: 주 노드가 복제 실패를 `failed_replicas` 로 알리고,
  API 가 배치 서비스 `POST /suspect` 로 전하면, 그 노드가 다음 하트비트를 보내기 전까지 그 노드가 든 그룹은 쓰기 배정에서 빠진다.
  그래서 멈춘 직후 첫 쓰기 한 번만 503 이 나고 S3 클라이언트 재시도가 남은 그룹으로 간다.
- 이 과정에서 버그 하나를 찾았다: 저장소가 본문을 읽기 전에 실패해도 "본문이 짧다(400 IncompleteBody)"로 답하고 있었다.
  400 은 클라이언트가 다시 시도하지 않는다. 본문이 정말 일찍 끝났을 때(EOF)만 400, 아니면 503 으로 고쳤다.
- 아직 없는 것(3-2): 다운 노드 대체·재복제. 지금은 노드가 죽으면 그 노드가 든 그룹이 사본 2개로 버티며 쓰기 대상에서 빠져 있다.

### 10.8 3-2 결과 (`feat/objstore-repair`)

- 배치 서비스: `PLACEMENT_REPLACE_AFTER`(기본 5m) 넘게 다운인 구성원을 그룹 밖의 건강한 노드로 대체(Syncing) → 하트비트 응답으로
  재복제 지시(출처 = 동기화된 구성원) → 다 채웠다는 보고로 InSync. 돌아온 옛 구성원에게는 그룹이 다시 온전해진 뒤에만 그룹을 지우라고 한다.
- 데이터 노드: 재복제는 출처 목록을 id 순으로 훑으며 같은 사본(크기·CRC)은 건너뛰어, 끊겨도 다시 하면 이어서 채운다.
  지운 그룹이 쓰기 볼륨에 있으면 그 볼륨을 봉인해 압축이 바로 회수하게 했다(E2E 에서 발견: 안 그러면 볼륨이 찰 때까지 89 MB 가 남았다).
- API: 쓰레기 수집 목록을 동기화된 구성원 **모두의 합집합**으로 — 잠깐 내려갔던(대체 전) 구성원이 놓친 삭제의 사본도 찾는다.
- E2E(compose, 대체 지연 30s):
  - **업그레이드 리허설**: 3차 전 코드(429ae7e, 단일 노드)로 데이터를 쓴 뒤 같은 볼륨에 현재 코드를 올림 → 배치 서비스가 dn1 의 그룹 1 을
    받아들이고 두 노드가 0.2초 만에 채워 그룹 1 이 쓰기 가능. 기존 객체 8개 목록·내용 동일, 모든 blob 이 구성원 3곳에.
  - **영구 장애**: 그룹 3개에 속한 dn2 정지 → 30초 뒤 세 그룹 모두 그룹 밖 유일한 노드로 대체·재복제 → 전 그룹 쓰기 가능, 읽기 20/20, 사본 위치 전부 일치.
  - **복귀**: dn2 재기동 → 첫 하트비트에 옛 그룹 3개(18 blob) 삭제 지시 → dn2 는 빈 예비 노드가 된다. 읽기·사본 위치 그대로.

### 10.9 3-3 소거 코드 설계 (`feat/objstore-erasure`)

| 항목 | 결정 |
|---|---|
| 부호 | 리드-솔로몬 4+2, GF(2⁸)(원시 다항식 0x11d). 패리티 행렬은 **코시 행렬** — [I; C] 의 어떤 4행을 골라도 역행렬이 있어 6조각 중 아무 4개로 복원된다 |
| 조각 | blob 을 연속된 4조각(크기 S = ⌈L/4⌉, 끝은 0 으로 채움)으로 나누고 같은 위치 바이트마다 패리티 2개. 줄무늬 없음 → 조각이 성하면 Range 읽기가 조각에서 바로 된다 |
| 그룹 | 6노드 그룹(서로 다른 zone). 구성원 순서 = 조각 번호(0~3 데이터, 4~5 패리티). 같은 blob id 로 노드마다 자기 조각 하나 |
| 쓰기 | 배치 서비스가 크기를 보고 고른다: `PLACEMENT_EC_MIN_SIZE`(기본 1 MiB) 이상이고 쓸 수 있는 소거 코드 그룹이 있으면 소거 코드, 아니면 복제. 주 노드(조각 0)가 받아 스풀하고 인코딩해 6조각을 흘려보낸다 |
| 읽기 | API 는 아무 동기화 구성원에 구성원 목록(조각 순서)을 실어 보낸다. 그 노드가 필요한 데이터 조각 범위를 모아 이어 준다. 조각 주인에 닿지 못하면 다른 4조각의 같은 위치를 읽어 **복원**한다 |
| 재복제 | 대체 구성원은 복사가 아니라 **재구성**한다: 다른 4조각을 읽어 자기 조각을 계산한다(조각 하나를 위해 4배를 읽는다 — 교재가 말한 복구 비용) |
| 한계 | 그룹은 만들 때 구성원이 정해진다 — 나중에 붙은 노드는 새 그룹이나 대체로만 쓰인다(기동 유예가 동시 기동 노드를 모아 준다). 6노드 그룹은 노드 하나만 내려가도 쓰기에서 빠진다(읽기는 2개까지 잃어도 된다). 6노드뿐이라 대체 노드가 없어 복구는 노드가 돌아와야 한다. ~~매핑 재구성(rebuild-index)은 조각 번호·원래 크기를 되살리지 못한다(헤더에 없음)~~ → 3-5 의 needle v3 로 해소(11.1절, v3 로 쓴 조각부터) |

### 10.10 3-3 결과 — 복제 대 소거 코드 실측

compose: 데이터 노드 6개(zone a~f), 복제 그룹 4개 + 소거 코드(4+2) 그룹 1개, 1 MiB 이상은 소거 코드.
작업: 4 MiB 객체 20개(80 MiB, 소거 코드) + 200 KiB 객체 200개(39 MiB, 복제).

| 항목 | 3중 복제 | 4+2 소거 코드 | 교재 |
|---|---|---|---|
| 저장 효율(노드에 저장된 양 ÷ 원래 크기) | **3.00 배** | **1.50 배** | 300% 대 150% |
| 견디는 손실 | 노드 2개 | 조각 2개 — 2개 손실에도 20/20·Range 20/20 바이트 일치 | 같음 |
| 3번째 손실 | — | 깔끔한 503(4~9초, 클라이언트 재시도 대상) | 데이터 손실 |
| 복구 비용(읽어 온 양 ÷ 다시 만든 양) | **1.00 배**(58.6 MiB 복사) | **4.00 배**(조각 20 MiB 를 위해 80 MiB 읽음, 0.28초) | 소거 코드가 무겁다 |
| 읽기 | 사본 하나 | 데이터 조각 4개 주인에게서(성하면 복원 없음) | 소거 코드가 느리다 |

- 재구성한 조각은 잃은 조각과 바이트 단위로 같고(단위 테스트), 그 조각을 포함해 다시 두 조각을 잃어도 읽힌다(E2E).
- Mini Drive 통합 17종·게이트웨이 스모크가 이 클러스터 위에서 통과 — 1 MiB 넘는 업로드(멀티파트 파트)가 소거 코드로 저장됐다.

**E2E 가 찾아낸 것**(모두 고침):
1. 복제 그룹 선택이 같은 노드 묶음을 되풀이했다(그룹 1·3, 2·4) → 이미 함께 묶인 노드 쌍을 피해 고른다.
2. 조각 셋을 잃은 GET 이 52초 뒤 200 + 빈 본문으로 끝났다. 원인이 세 겹이었다:
   멈춘 컨테이너의 이름 풀이가 바깥 DNS 로 넘어가 수 초씩(기본 연결 제한 30초) → 노드↔노드·API→노드 연결 제한 2초,
   코디네이터가 200 을 보낸 뒤 복원 불가를 앎 → 조각을 헤더 전에 모두 연다,
   API 도 헤더를 쓴 뒤 본문을 엶 → 본문(첫 세그먼트)을 먼저 연다. 덧붙여 알려진 장애 조각은 마지막에 시도(힌트 헤더),
   닿는 코디네이터의 503 은 소거 코드 그룹에서 확정 답으로 보고 다른 구성원에 묻지 않는다.
3. 소거 코드 쓰기가 실패할 때 모든 조각 전송을 끊으면, 이미 조각을 다 받은 구성원의 저장과 정리가 경합해 조각이 남았다
   → 실패한 구성원이 있어도 나머지에는 끝까지 보내 결과를 확정한 뒤 정리한다.

**남은 한계**: ~~그룹 구성원은 만들 때 정해지고 노드가 돌아와도 다시 퍼뜨리지(재균형) 않는다 — 대체가 몰리면 묶음이 한쪽으로
쏠린다(E2E 에서 복제 그룹 4개가 같은 세 노드로 모인 것을 봤다).~~ → **3-6 에서 해소**: 계획된 대체로 옮긴다(12절, 같은 상황을 E2E 로 재현해 6번 옮겨 풀었다). ~~소거 코드 그룹은 노드가 6개뿐이면 대체할 노드가 없다.~~
→ **3-4 에서 해소**: 노드 14개, 4+2·8+4 그룹 모두 대체·재구성을 E2E 로 확인했다(10.12).
~~매핑 재구성(rebuild-index)이 조각 번호·원래 크기를 되살리지 못하는 한계는 그대로다.~~ → 3-5 에서 해소(11.1절).

### 10.11 3-4 설계 — 그룹마다 부호 고르기 (`feat/objstore-wide-ec`)

교재 그림 16 의 8+4 를 4+2 옆에 둔다. 부호는 **그룹의 속성**이다 — 그룹을 만들 때 정하고 바꾸지 않는다.

| 항목 | 결정 |
|---|---|
| 노드 | 데이터 노드 14개(zone a~n). 8+4 그룹(12노드) 밖에도 노드가 둘 남아 대체가 된다. compose 는 `x-datanode` 앵커로 노드마다 id·zone·주소·볼륨만 적는다 |
| 그룹의 부호 | 배치 서비스 SQLite `groups` 에 `data_shards`·`parity_shards` 열(기본값 4·2 — 3-3 의 소거 코드 그룹은 그대로 4+2). 그룹 크기 = k+m, 구성원 순서 = 조각 번호(0..k-1 데이터, k.. 패리티) |
| 설정 | `PLACEMENT_EC_PROFILES=4+2:1,8+4:1`(부호:그룹 수). 3-3 의 `PLACEMENT_EC_GROUPS=N` 은 `EC_PROFILES` 가 비어 있을 때만 `4+2:N` 으로 읽고 경고를 남긴다(하위 호환). compose 는 새 설정만 쓴다. 부호는 1 ≤ k·m, k+m ≤ 32 |
| 배정 | 크기 < `PLACEMENT_EC_MIN_SIZE`(1 MiB) → 복제. 그 이상 → 소거 코드: 크기 ≥ `PLACEMENT_EC_WIDE_MIN_SIZE`(4 MiB) 면 넓은 부호(8+4)부터, 아니면 좁은 부호(4+2)부터. 원하는 부호의 그룹이 쓸 수 없으면 다른 부호, 그것도 없으면 복제(3-3 폴백과 같은 정신 — 쓰기를 멈추지 않는다). 부호가 셋 이상이면 조각 수 순으로 늘어놓고 같은 규칙. Mini Drive 업로드 파트(8 MiB)는 8+4 로 간다 |
| 부호 전달 | API → 노드 요청에 **`X-Objstore-Code: k+m`**(쓰기는 주 노드, 읽기는 코디네이터). API 는 클러스터 맵·배정 응답의 `data_shards`·`parity_shards` 에서 읽는다. 노드는 조각 수로 부호를 짐작하지 않는다(6조각이 4+2 일 수도 3+3 일 수도 있다) — 부호와 `X-Objstore-Shards` 수가 다르면 400. 헤더가 없으면 4+2(3-3 의 API 호환) |
| 재구성 | 배치 서비스의 재구성 지시(하트비트 응답)에 `data_shards`·`parity_shards` 를 싣는다. 대체 구성원은 다른 조각 k 개를 읽어 자기 조각을 계산한다 — 8+4 는 조각 하나에 8배를 읽는다. 지시에 부호가 없으면 4+2 |
| 대체 | 3-2 의 규칙 그대로(다른 구성원과 zone 이 겹치지 않는 건강한 노드). 노드가 14개라 8+4 그룹에도 4+2 그룹에도 대체할 노드가 있다 |
| 조각 헤더 | 그대로(Shard{Index, LogicalSize}). 부호는 그룹(배치 서비스)이 안다 — needle 에 적지 않는다. → 3-5 에서 needle v3 에 조각 번호·원래 크기·부호를 함께 적는다(매핑 재구성용). 원본은 여전히 그룹이다 |

### 10.12 3-4 결과 — 복제 / 4+2 / 8+4 실측

compose: 데이터 노드 14개(zone a~n), 복제 그룹 4개 + 4+2 그룹 1개 + 8+4 그룹 1개, 대체 지연 30s(측정용).
작업(boto3 단일 PUT): 200 KiB × 200(39.1 MiB, 복제), 2 MiB × 20(40 MiB, 4+2), 8 MiB × 10(80 MiB, 8+4).
배정 기준대로 모든 blob 이 기대한 그룹에 갔다(복제 200·4+2 20·8+4 10, 모두 구성원 전원에 조각/사본).

| 항목 | 3중 복제 | 4+2 소거 코드 | 8+4 소거 코드 | 교재 |
|---|---|---|---|---|
| 그룹 크기(노드) | 3 | 6 | 12 | — |
| 저장 효율(노드에 저장된 양 ÷ 원래 크기) | **3.00 배**(117.2 / 39.1 MiB) | **1.50 배**(60 / 40 MiB) | **1.50 배**(120 / 80 MiB) | 300% 대 150%(표 5) |
| 견디는 손실 | 노드 2개 | 조각 2개 | 조각 4개 — 4개 손실에도 GET 10/10·Range 10/10 바이트 일치 | m 개 |
| 한 개 더 잃으면 | — | 503(3-3) | 깔끔한 503, 2.0~4.0초(재시도 없는 한 번) | 데이터 손실 |
| 복구 비용(읽어 온 양 ÷ 다시 만든 양) | 1.00 배(3-3) | **4.00 배**(10 MiB 를 위해 40 MiB) | **8.00 배**(10 MiB 를 위해 80 MiB) | k 배 — 넓을수록 무겁다 |
| 복구 시간(blob 20개 / 10개, 같은 호스트) | — | 0.23 초 | 0.32 초 | — |
| 정지 → 대체 → InSync | — | 30 s 뒤 대체 → +9.3 s(하트비트 주기 5 s 가 대부분) | 30 s 뒤 대체 → +9.6 s | — |
| 읽기 | 사본 하나 | 데이터 조각 4개 주인에게서 | 데이터 조각 8개 주인에게서 | 넓을수록 요청 수가 많다 |

- **대체 재구성**: 두 그룹 모두에 든 dn13 을 정지 → 30초 뒤 4+2 는 dn1, 8+4 는 그룹 밖 여분 노드 dn4 가 대체 구성원이 되어
  다른 조각 4개·8개를 읽어 자기 조각을 만들었다(로그 `fetched_bytes`/`stored_bytes`). 저장 효율은 1.50 배 그대로,
  읽기 230/230·Range 230/230.
- **대체 후 재손실**: 재구성한 조각을 포함해 8+4 에서 넷(dn3·dn1·dn8·dn4), 4+2 에서 둘(dn1·dn4)을 잃어도 230/230 바이트 일치.
  그대로 30초 넘게 두자 연쇄 대체(9건)가 일어났고, 노드를 되살린 뒤 모든 그룹이 InSync·230/230·구성원 전원에 조각.
- 손실 직후 배치 서비스가 아직 모를 때(하트비트 15s 전) 8+4 GET+Range 20건이 33~43초 — 멈춘 노드 넷에 연결 제한 2초씩.
  배치 서비스가 다운을 안 뒤로는 230건 전체가 4초.
- Mini Drive 통합 17종(LLM 제외)·게이트웨이 스모크 11/11 이 이 클러스터 위에서 통과. 스모크의 25 MiB 업로드는
  8 MiB 파트 셋이 8+4 로, 끝 파트(1 MiB 남짓)가 4+2 로 저장됐다.

**E2E·테스트가 찾아낸 것**(모두 고침):
1. **다른 자리의 조각을 그 자리 조각으로 썼다(데이터 오류)**. 노드 넷을 30초 넘게 멈춘 뒤 되살리자 8+4 GET 10개가
   200 + 틀린 바이트였다. 대체로 빠졌던 dn4(옛 조각 0)가 돌아와 같은 그룹 자리 1 의 대체가 되었는데, 재구성이 "blob 이 이미 있다"며
   건너뛰고 동기화를 알렸고, 코디네이터는 자리 1 에서 조각 0 바이트를 받아 이어 붙였다. 3-3 에는 대체 노드가 없어 드러나지 않았다.
   → 재구성은 가진 조각의 번호가 지시한 자리와 다르면 지우고 다시 만든다. 조각 바이트 응답에 번호(`X-Objstore-Shard-Index`)를 싣고
   읽는 쪽은 기대한 번호가 아니면 버리고 복원한다(이중 방어). 다시 돌린 E2E 에서 같은 상황(dn13 이 옛 자리 4 → 자리 0)에 조각을 새로 만들었다.
2. 조각 다섯을 잃은 8+4 GET 의 503 이 8초 걸렸다 — 닿지 않는다고 알려진 조각 넷을 하나씩 열며 연결 제한 2초가 쌓였다.
   → 모자랄 때 힌트 조각은 한꺼번에 연다. 8.0초 → 2.0초.
3. 구성원 둘이 잇달아 대체될 때 먼저 대체된 쪽의 재구성이 30초 걸렸다(blob 20개 × 아직 내려간 구성원에 연결 제한).
   → 재구성 중 닿지 못한 자리는 다음 blob 부터 마지막에 시도한다.
4. (Java 테스트) 복제 그룹에는 `data_shards` 가 없는데 Jackson 3 은 빠진 원시형(int) 필드를 거절해 클러스터 맵을 못 읽었다 → `Integer`.
5. (Go 테스트, 3-4 와 무관) 데이터 노드 목록의 기본 상한이 "지금(밀리초)" 이라 같은 밀리초에 쓴 blob 이 빠졌다 —
   `TestListCompactStats` 가 main 에서도 반쯤 실패하던 원인. 기본값을 1ms 뒤로.

**남은 한계**:
- ~~그룹 재균형이 없다(3-3 과 같음). 연쇄 대체 뒤 복제 그룹 3 이 dn9·dn10·dn7 로, 4+2 와 8+4 가 여러 노드를 공유하는 식으로 묶음이 바뀐 채 남는다.~~
  → **3-6 에서 해소**(12절): 과적 노드·복제 그룹 겹침이 있으면 한 번에 한 자리씩 덜 쓰인 노드로 옮긴다. 소거 코드 그룹끼리 노드를 공유하는 것은 그대로다(넓은 그룹은 겹칠 수밖에 없다 — 겹침 조건에서 뺐다).
- 8+4 는 노드 하나만 내려가도 쓰기에서 빠지고(읽기는 넷까지 된다) 큰 blob 은 4+2, 그다음 복제로 간다 — 넓은 그룹일수록 쓰기 가용성이 낮다.
- ~~배치 서비스가 다운을 알기 전(최대 15초)에는 멈춘 노드마다 연결 제한 2초를 기다려 소거 코드 읽기가 느리다.~~
  → **3-7 에서 해소**(13절): 읽기 경로(API·코디네이터)가 닿지 못한 노드를 알리고 배치 서비스가 확인해 의심으로 표시한다.
  같은 측정(8+4 조각 넷 손실, GET 20)이 44.6초 → 12.9초, 첫 요청 42.4초 → 10.4초(요청 안에서 닿지 못한 조각을 다시 기다리지 않게 고친 것 포함).
- 힌트 조각을 한꺼번에 열면 남는 조각 요청도 열었다 닫는다(장애 중 읽기에만). 재구성 비용 집계는 연 구간을 세므로 이 경우 조금 커질 수 있다.
- ~~매핑 재구성(rebuild-index)이 조각 번호·원래 크기를 되살리지 못한다(조각 헤더에 없음).~~ → 3-5 에서 해소(11.1절).
- 배포판은 노드 14개 × 메모리 상한 512 MiB(상한일 뿐 예약은 아니다). 기존 서버에 올리면 새 노드 dn7~14 로 8+4 그룹이 생기고 기존 그룹은 그대로다.

**교재 ↔ 구현**:

| 교재 | 우리 구현(파일:함수) |
|---|---|
| 그림 16 소거 코드 8+4(데이터 8 + 패리티 4, 아무 4개 손실 복원) | `datanode/internal/erasure/codec.go`: `New`(코시 행렬 [I; C]), `Encode`, `Reconstruct` — 8+4 1~4 손실 793 경우 테스트 `erasure/wide_test.go` |
| 데이터 → 조각 나누기·흩기 | `datanode/internal/server/erasure.go`: `putErasure`, `encodeInto` |
| 조각 모아 읽기·복원 | `datanode/internal/server/erasure.go`: `getErasure`; `datanode/internal/ecio/ecio.go`: `ReadShard`, `Reconstruct` |
| 표 5 복제 대 소거 코드(효율·복구 비용·읽기) | 크기로 방식 고르기 `placement/internal/placement/service.go`: `preferenceFor`, `Assign`; 실측은 10.10·10.12 |
| 부호를 그룹마다 | `service.go`: `Code`, `ParseECProfiles`, `createMissingGroups`, `groupSize`; API `adapter/out/cluster/ClusterMap.java`: `GroupView.code`, `DataNodeClient.java`: `putPrimary`·`open`(`X-Objstore-Code`) |
| 장애 도메인(구성원은 서로 다른 zone) | `service.go`: `pickNodes`; 대체도 같은 규칙 `repair.go`: `replaceLostMembers` |
| 복구(교재: 소거 코드는 복구가 비싸다) | 지시 `repair.go`: `instructionsFor`; 재구성 `datanode/internal/cluster/sync.go`: `pull`, `rebuildShard`(읽은 양 `fetched_bytes`) |

## 11. 3-5 — 저장 엔진 다듬기: needle v3, 쓰기 볼륨 N개 (`feat/objstore-store-v3`)

3-4 까지 미뤄 둔 저장 엔진(3절) 숙제 둘. 하나는 소거 코드가 남긴 한계(10.9: 매핑을 잃으면 조각 정보를 못 되살림),
하나는 1차부터 미룬 측정(3.1·6절: 쓰기 볼륨 1 대 N).

### 11.1 needle v3 — 조각 정보를 헤더에

| 항목 | 결정 |
|---|---|
| 형식 | `"OBJ3" \| blob_id(16) \| length(8) \| group(4) \| flags(1) \| shard_index(1) \| k(1) \| m(1) \| logical_size(8) \| data \| crc32c(4) \| 패딩`. 헤더 44바이트. flags 0번 비트 = 조각. k·m 이 0 이면 부호 모름 |
| 호환 | 새 쓰기는 모두 v3. v1(28)·v2(32)는 그대로 읽는다 — 한 볼륨에 섞여 있어도 된다. `headerSize`·`needleSizeSQL` 을 형식별로 |
| data.db | 마이그레이션 7·8: `blobs.data_shards`·`parity_shards`. **기존 조각 행은 NULL(모름)** — 3-4 이후 8+4 조각이 있어 4/2 로 채우면 틀린 값이 된다. 부호의 원본은 그대로 그룹(배치 서비스)이고, 읽기·재구성은 요청·지시의 부호를 쓴다. 이 열은 매핑 재구성과 진단용 |
| 부호 전달 | 주 노드 → 구성원 조각 PUT 에 `&k=&m=`(없으면 모름 — 옛 주 노드와 섞여 돌 수 있다). 재구성은 지시의 부호를 적는다 |
| rebuild-index | v3 에서 조각 번호·원래 크기·k·m 을 되살린다(보고에 `shards`). v1·v2 조각은 여전히 통째 blob 으로 보인다 |
| 압축 | needle 을 통째로 복사하므로 v3 헤더가 그대로 간다(테스트로 확인 — 압축 뒤 rebuild-index 도 조각 정보 복원) |
| 스크러버 | v3 헤더의 조각 정보도 매핑과 대조한다 |

E2E(격리 스택, 노드 14개): 업로드 뒤 노드 data.db 가 user_version 8, 복제 blob 은 v3·조각 아님, 4+2·8+4 조각은 v3·k/m 기록.
dn7 을 멈추고 `rebuild-index` → `shards: 9` 로 8+4 조각 9개를 그대로 되살렸고, 다시 띄운 뒤 스모크 11/11.

### 11.2 쓰기 볼륨 N개 — 결정 표와 고르기 정책

| 항목 | 결정 | 이유 |
|---|---|---|
| N | 기본: GOMAXPROCS ≤ 2 면 그 수, 아니면 `⌈log2 GOMAXPROCS⌉` (1→1, 2→2, 4→2, 8→3, 16→4). GOMAXPROCS 는 컨테이너 CPU 제한을 따르므로(Go 1.25+) **N 은 compose 의 `cpus` 로 정한다** — 데이터 노드마다 `cpus: "2.0"` → N = 2. `DATANODE_WRITE_VOLUMES` 는 측정·비상용 덮어쓰기 | 사용자 결정 — 디스크 하나에 fsync 를 코어 수만큼 걸어도 빨라지지 않고, 열린 볼륨마다 끝이 덜 찬 채 남는다. 처음 정한 `max(1, ⌈log2⌉)` 은 2코어에서 1이 되고, 서버의 `cpus: 1.0` 제한 때문에 실제로는 1개로 돌았다(측정은 제한 없는 로컬 16코어 = 4개) → 2코어까지는 코어 수로 바꾸고 CPU 할당을 2로 올렸다 |
| 잠금 | 볼륨마다 "잡힘(busy)" 표시 하나(풀 잠금 아래). 잡은 쓰기 하나만 그 파일에 이어 붙이고 fsync 한다 | 교재의 "코어마다 전용 읽기·쓰기 파일" |
| 매핑 커밋 | `dbw` 뮤텍스로 직렬(SQLite 단일 작성자). 모든 data.db 쓰기(Delete·스크러버·압축·봉인)도 같은 잠금 | SQLite 의 바쁨 대기(busy_timeout)는 점점 길게 자며 재시도해 넘겨주기가 느리다 |
| 볼륨 번호 | 풀이 단조 증가 번호를 준다(기동 시 data.db 와 디스크 파일의 최대 + 1) | 쓰기 볼륨이 여럿이면 "최대 + 1" 이 압축으로 지운 번호를 다시 줄 수 있다 — 그 번호의 옛 파일을 아직 읽는 요청과 겹친다 |
| 기동 | 봉인 안 된 볼륨을 모두 열어 **각각** 꼬리 검사(커밋된 끝보다 길면 자름, 짧으면 오류). N 보다 많으면 덜 찬 것부터 봉인 | 쓰다 죽은 꼬리가 여러 볼륨에 있을 수 있다 |
| 기다림 | 온 순서(FIFO). 쉬는 볼륨이라도 먼저 기다리던 쓰기의 needle 이 들어가면 양보. 안 들어가면 뒤의 쓰기가 가져가도 됨 | 측정에서 발견 — 처음 구현(Broadcast + 끼어들기)은 볼륨 1·동시 16 에서 p99 716 ms(p50 의 200배) |
| 봉인 여유 | `SealSlack` 기본 16 MiB(Mini Drive 파트 8 MiB 의 두 배), VolumeMax/4 이하. `DATANODE_SEAL_SLACK` | 남은 공간이 이보다 적은 볼륨은 "거의 찼다" — 큰 needle 은 못 받지만 작은 needle 로 채울 수 있다 |

**볼륨 고르기**(`writers.go: acquireVolume`, needle 크기 n):

1. 쉬고 n 이 들어가는 볼륨 중 **남은 공간이 가장 적은 것**(best fit) — 볼륨을 끝까지 채운다. 그래서 큰 needle 은 들어가는 다른 볼륨으로, 거의 찬 볼륨은 작은 needle 이 채운다.
2. 볼륨이 N개 미만이면 새 볼륨을 연다(동시 쓰기가 늘면 볼륨이 N개까지 는다).
3. N개인데 쉬는 볼륨 중 거의 찬 것(남은 < 봉인 여유)이 있으면 그것을 봉인하고 그 자리에 새 볼륨. — 제안에 없던 단계. 없으면 거의 찬 볼륨 N−1 개가 자리를 차지한 채 8 MiB 파트가 모두 한 볼륨에 몰려 다시 직렬이 된다.
4. n 이 들어가는 볼륨이 쓰는 중이면 기다린다(처리량 우선, 볼륨을 더 늘리지 않음).
5. 어디에도 안 들어가면: 쓰는 중인 거의 찬 볼륨에 "놓으면 봉인" 표시를 하고 기다린다(표시된 볼륨은 새 쓰기에 주지 않음). 거의 찬 볼륨이 없으면(한도 근처의 큰 needle) 가장 찬 쉬는 볼륨을 봉인한다. 빈 볼륨은 한도보다 큰 needle 도 받는다(1차 규칙 유지).

놓을 때(`releaseVolume`) 남은 공간이 가장 작은 needle(48바이트)보다 적으면 바로 봉인한다. 압축(`moveBatch`)도 같은 풀에서 볼륨을 잡으므로
압축이 한 볼륨에 32 MiB 를 옮기는 동안 업로드는 다른 볼륨에 쓴다. 그룹을 버리면(`DropGroup`) 그 사본이 든 쓰기 볼륨을 **모두** 봉인한다(쓰는 중이면 놓을 때).
`rebuild-index` 는 마지막 볼륨만 쓰기 볼륨으로 두고 나머지를 봉인한다(남은 공간만 덜 쓰일 뿐 안전).

### 11.3 측정 — 쓰기 볼륨 1 대 기본 N(4)

- 방법: Go 테스트 `TestMeasureWriteVolumes`(`DATANODE_MEASURE_DIR` 가 있을 때만), 저장 엔진 직접 호출(HTTP·스풀 제외 — 본문은 메모리), 칸마다 새 Store, 320 MiB(200 KiB × 1638, 8 MiB × 64)를 3번(볼륨 수를 번갈아) 재서 중앙값.
- 환경: WSL2(16코어) ext4(`/dev/sde`, Windows 호스트의 가상 디스크). **fsync 는 실제로 장치까지 간다** — 4 KiB 덧붙임 + fsync 가 p50 1.6 ms·p99 3.0 ms
  (tmpfs 처럼 무시되면 수 µs). Docker Desktop 볼륨 안에서도 1.6 ms 로 같다. 같은 머신에 다른 컨테이너들이 돌고 있었다. 한 번 잰 값은 호스트 플러시 멈춤으로 가끔 수백 ms 튀어 3회 중앙값을 적는다.

| 크기 | 동시 쓰기 | 볼륨 1: MB/s | 볼륨 1: p50 / p99 ms | 볼륨 4: MB/s | 볼륨 4: p50 / p99 ms | 배 |
|---|---|---|---|---|---|---|
| 200 KiB | 1 | 57 | 3.3 / 6.3 | 58 | 3.3 / 5.5 | 1.0 |
| 200 KiB | 4 | 54 | 13.6 / 26.8 | **122** | 6.2 / 11.7 | 2.3 |
| 200 KiB | 16 | 58 | 52.7 / 84.1 | **123** | 23.1 / 53.2 | 2.1 |
| 8 MiB | 1 | 534 | 14.4 / 22.6 | 540 | 14.3 / 25.0 | 1.0 |
| 8 MiB | 4 | 626 | 49.2 / 67.0 | **1163** | 26.0 / 49.6 | 1.9 |
| 8 MiB | 16 | 555 | 203.5 / 278.4 | **1251** | 93.4 / 123.8 | 2.3 |

(볼륨 4 는 동시 쓰기 1 이면 볼륨 1개만 쓰고, 4·16 이면 4개 모두 썼다. FIFO 기다림 전 첫 측정에서 볼륨 1·동시 16·200 KiB 의 p99 는 716 ms 였다.)

**해석**
- 동시 쓰기 1 은 같다 — 쓰기 볼륨 수는 동시성이 있을 때만 의미가 있다. 동시 4 부터 처리량 약 2배, 지연 절반.
- 볼륨 1 은 동시 쓰기를 늘려도 처리량이 그대로고 지연만 줄 길이만큼 는다(교재가 말한 "쓰기 직렬"). p99 ≈ 동시 수 × 한 번의 쓰기 시간.
- 4배가 아니라 2배인 이유: 200 KiB 는 **매핑 커밋이 직렬**이라서다. 한 번의 쓰기 = 데이터 fsync(~1.6 ms) + SQLite WAL 커밋 fsync(~1.6 ms, `synchronous=FULL`).
  볼륨이 넷이면 데이터 fsync 는 겹치지만 커밋은 dbw 아래 하나씩이라 커밋 fsync 1.6 ms 당 하나 → 약 620 건/s × 200 KiB ≈ **123 MB/s 가 천장**이고 실측이 거기에 붙었다.
  8 MiB 는 데이터 쓰기가 길어 커밋 비중이 작고 디스크 대역(약 1.2 GB/s)이 천장이다.
- 그래서 N 을 더 키워도 작은 쓰기는 빨라지지 않는다 — log2 코어 결정과 맞는다.

**그룹 커밋 제안(구현 안 함)**: 작은 쓰기가 많아지면, 커밋을 기다리는 쓰기들의 매핑 INSERT 를 한 트랜잭션으로 모아 커밋 fsync 를 나눠 쓰면
200 KiB 의 천장(커밋 직렬)이 데이터 fsync 쪽(볼륨 N개 병렬)으로 옮겨 간다. 30명 규모 Mini Drive 의 실제 부하(동시 업로드 몇 건, 파트 8 MiB)에서는
8 MiB 가 이미 디스크 대역에 붙어 있어 지금은 필요 없다. 필요해지는 신호: 썸네일·작은 파일 대량 업로드에서 노드 쓰기가 ~600 건/s 에 붙을 때.

### 11.4 찾은 것

1. **기다리는 쓰기의 굶주림**(측정에서): `sync.Cond.Broadcast` 는 순서가 없고 새로 온 쓰기가 끼어들어 p99 가 p50 의 200배 → FIFO 양보 규칙(11.2 표).
2. **볼륨 번호 재사용 위험**(설계 검토): 쓰기 볼륨이 여럿이면 압축으로 지운 높은 번호를 "최대 + 1" 이 다시 준다 → 단조 증가 번호(`TestVolumeIDsNeverReused`).
3. 3-4 까지의 `needleSizeSQL` 은 `ELSE 32` 라 새 형식이 생기면 살아 있는 크기·압축 대상 계산이 틀어진다 → 형식별 CASE(`TestMixedFormatVolume` 이 Stats 와 볼륨 크기를 대조).
4. 거의 찬 볼륨이 N−1 자리를 차지하면 큰 needle 이 한 볼륨에 몰린다 → 고르기 3단계(거의 찬 쉬는 볼륨은 자리가 필요할 때 봉인).

### 11.5 남은 한계

- v3 이전(v1·v2)에 쓴 조각은 매핑을 잃으면 여전히 조각 정보를 못 되살린다. 마이그레이션 전 조각 행의 부호는 NULL 이다.
- 매핑 커밋이 직렬이라 작은 쓰기의 천장이 커밋 fsync 로 정해진다(그룹 커밋은 제안만).
- FIFO 는 줄 맨 앞의 큰 needle 이 그 볼륨에 들어가는 뒤의 쓰기를 막는다(공정성을 위해 받아들임). 열린 쓰기 볼륨은 최대 N−1 개까지 거의 찬 채로 남을 수 있다.
- 측정은 한 머신(WSL·가상 디스크·SSD 하나)·저장 엔진 직접 호출이다. HTTP·스풀·복제·소거 코드가 붙은 노드 전체 처리량은 재지 않았다.
- N 은 기동 때 정해진다(바꾸려면 재기동 — 줄이면 덜 찬 볼륨부터 봉인).

**교재 ↔ 구현**:

| 교재(9장) | 우리 구현(파일:함수) |
|---|---|
| 「여러 작은 객체를 큰 파일 하나에」 — 읽기·쓰기 파일에 이어 붙이고 가득 차면 읽기 전용으로 | `datanode/internal/store/store.go`: `put`, `appendNeedle`, `commitPut`; 봉인 `writers.go`: `releaseVolume`, `sealLocked` |
| 같은 문제: 쓰기가 직렬이라 코어가 많아도 막힌다 → 코어마다 전용 읽기·쓰기 파일 | `writers.go`: `writePool`, `acquireVolume`(볼륨 고르기·FIFO), `defaultWriteVolumes`(코어 수의 로그); 측정 `store/measure_test.go`: `TestMeasureWriteVolumes`(11.3) |
| 토론거리 3(노트) — 쓰기 파일을 몇 개로? 직렬 병목은 어디로 가나 | N = 코어 2개까지는 코어 수, 그 위는 ⌈log2 코어⌉(CPU 할당으로 조절), 남는 직렬은 매핑 커밋(`commitPut` 의 `dbw`) — 11.3 해석·그룹 커밋 제안 |
| object_mapping 을 잃으면 볼륨을 읽어 다시 만든다 | `store/needle.go`: `encodeHeader`·`decodeHeader`(v3 조각 정보); `store/rebuild.go`: `RebuildIndex`, `scanVolume` |
| 압축 — 살아 있는 객체를 새 파일로 복사 | `store/compact.go`: `moveBatch`(needle 통째 복사, 쓰기 풀에서 볼륨을 잡는다) |

## 12. 3-6 — 그룹 재균형: 계획된 대체 (`feat/objstore-rebalance`)

3-2 의 대체는 고장 난 자리만 메운다. 그 결과 노드가 몇 개 함께 내려갔다 돌아오면 그룹 구성원이 남은 노드로 몰린 채 남는다
(3-3 E2E: 복제 그룹 4개가 같은 세 노드에, 3-4 E2E: 연쇄 대체 뒤 묶음이 바뀐 채). 몰린 노드 둘을 함께 잃으면 여러 그룹이 한꺼번에
사본 하나로 떨어지고, 복구도 그 몇 노드에 몰린다. 3-6 은 그 쏠림을 **계획된 대체** — 살아 있는 구성원 하나를 덜 쓰인 노드로 옮기기 —
로 푼다.

### 12.1 정의 — 무엇을 "몰렸다"고 보나

| 기호 | 뜻 |
|---|---|
| m(n) | 노드 n 이 구성원인 그룹 수. 복제·소거 코드 모두 센다(읽기 전용 같은 구분은 두지 않는다) |
| M | 모든 그룹의 구성원 자리 수 합 = Σ 그룹 크기. 복제 그룹 4개 + 4+2 + 8+4 면 12 + 6 + 12 = 30 |
| N | 살아 있는 노드 수(하트비트 15초 안) |
| ⌈M/N⌉ | 기준선. 자리 M 개를 노드 N 개에 아무리 고르게 나눠도 어떤 노드는 ⌈M/N⌉ 개를 갖는다(비둘기집 원리). 30자리·14노드면 ⌈2.14⌉ = 3 |

- **과적 노드**: m(n) > ⌈M/N⌉ — 피할 수 있는 만큼 더 쥐고 있다. 과적 초과분 = Σ max(0, m(n) − ⌈M/N⌉).
- **겹침**: 노드를 2개 이상 공유하는 복제 그룹 쌍 — 그 두 노드를 함께 잃으면 두 그룹이 동시에 사본 하나가 된다.
  겹침 초과분 = Σ(복제 그룹 쌍) max(0, 공유 노드 수 − 1). 쌍의 수가 아니라 이 값을 줄이는 이유: 세 노드를 다 공유하는 두 그룹에서
  한 자리를 옮기면 공유는 2 로 여전히 "겹침"이지만 나아졌다 — 쌍의 수로만 세면 첫 옮기기가 나아진 것으로 보이지 않아 영영 못 옮긴다
  (단위 테스트를 쓰다 찾음).
- 소거 코드 그룹은 겹침 조건에서 뺀다 — 8+4 는 노드 14개 중 12개를 쓰므로 다른 그룹과 겹칠 수밖에 없다. 과적 조건만 본다.
- **몰린 그룹**: 과적 노드를 구성원으로 갖거나, 겹침에 든 복제 그룹.
- 노드가 줄면 기준선이 올라간다: 내려간 노드의 자리는 M 에 남고 N 에서 빠진다(15자리·6노드 ⌈2.5⌉=3 → 4노드면 ⌈3.75⌉=4 — 그때는 과적이 아니다).
  재균형은 잠깐 내려간 노드가 있으면 쉬므로 실제로는 모든 노드가 살아 있을 때의 기준선으로만 옮긴다.

### 12.2 조치 — 계획된 대체

1. **고르기**: 몰린 그룹을 과적 노드를 가장 많이 포함한 순, 같으면 오래된 순(`created_at`)으로 본다. 그 그룹에서 과적 노드
   (또는 겹치는 상대 그룹과 공유하는 노드)의 자리 하나와, 그 자리를 받을 노드를 고른다. 받는 노드는 살아 있고 의심받지 않고,
   그룹의 다른 구성원과 zone 이 다르고, **그 그룹의 blob 을 하나도 갖지 않고 옛 구성원 기록도 없으며**(지워야 할 옛 사본·다른 자리 조각이
   섞이지 않게 — 3-4 의 데이터 손상과 같은 함정), 복제 그룹이면 새 겹침을 만들지 않는 노드다. 후보 중 남는 초과분·겹침이 적은 것,
   나가는 노드가 더 많이 쥔 것, 받는 노드가 덜 쥔 것, 여유 공간이 큰 것 순.
2. **옮기는 동안**: 그 자리는 옛 노드(동기화됨) 그대로다 — 클러스터 맵의 구성원 목록·조각 순서가 바뀌지 않으므로 API·코디네이터는
   아무것도 몰라도 되고 **읽기와 보호 수준이 그대로다**. 옮겨 받는 노드는 그룹의 `moving`(자리·from·to)으로 따로 적는다(`moves` 표).
   그룹은 쓰기 배정에서 빠진다(3-2 와 같은 규칙).
3. **기다림(drain)**: 옮기기를 정한 뒤 `PLACEMENT_REBALANCE_DRAIN`(기본 30초) 동안은 복사를 지시하지 않는다. 그룹을 쓰기에서 빼도
   **이미 배정받아 진행 중인 쓰기**는 옛 구성원에 들어간다 — 새 노드가 그 전에 목록을 뽑으면 그 blob 을 놓친다(설계 검토에서 찾음.
   3-2 의 고장 대체는 구성원이 이미 죽어 그 그룹의 쓰기가 실패하므로 이 경합이 없었다).
4. **복사**: 하트비트 응답의 재복제 지시에 `move: true`, 출처 = 옛 노드, 속도 상한(`rate_bytes_per_sec`)을 싣는다. 데이터 노드는
   - 복제: 옛 노드에서 복사(CRC 대조, 1배).
   - 소거 코드: **재구성하지 않고 옛 노드의 그 자리 조각을 그대로 복사**(1배 — 재구성은 k배). 응답의 `X-Objstore-Shard-Index` 가 그 자리와
     같을 때만 쓰고, 목록을 옛 노드에서 뽑았으면 그 CRC 와도 대조한다. 옛 노드에 닿지 못하거나 본문 도중에 끊기거나(10초 진행 없음 포함)
     번호·CRC 가 다르면 그 blob 부터 **재구성으로 넘어가고**, 다음 blob 부터는 바로 재구성한다.
5. **완료**: 다 채웠다는 보고(`synced_groups`)가 오면 자리를 새 노드(InSync)로 넘기고 옛 노드는 옛 구성원(`former_members`)이 된다 →
   그룹이 온전하므로 옛 노드의 다음 하트비트 응답에 `drop_groups` — 3-2 의 "이 그룹은 이제 네 것이 아니다" 를 그대로 쓴다.
6. **옮기는 도중의 고장**: 옮겨 받던 노드가 내려가면 그만두고(그룹이 바로 쓰기로 돌아온다), 받다 만 사본은 옛 구성원 기록으로 돌아오면 지운다.
   옛 노드가 `PLACEMENT_REPLACE_AFTER` 넘게 내려가면 옮겨 받던 노드를 그 자리의 고장 대체 구성원(Syncing)으로 올린다 — 받은 것은 건너뛰고 잇는다.

### 12.3 안전 규칙과 결정 표

| 항목 | 결정 | 이유 |
|---|---|---|
| 조치 | 계획된 대체(구성원 옮기기) | 아래 12.4 의 기각안 참고 |
| 언제 옮기나 | 과적 초과분·겹침 초과분·겹치는 쌍 수·max m(n) 이 **하나도 늘지 않고**, 과적 초과분이나 겹침 초과분 중 하나는 **줄 때만** | (과적 초과분 + 겹침 초과분) 이 매번 1 이상 주는 음 아닌 정수 → 유한 번에 멈추고 되돌리지 않는다(흔들림 없음). 단위 테스트: 수렴 뒤 5주기 동안 옮기기 0 |
| 몇 개씩 | **한 번에 하나**(클러스터 전체에서). 다음은 앞의 것이 끝난 뒤 다음 주기 | 옮기는 그룹은 쓰기에서 빠지고 복사가 디스크·망을 쓴다 — 한 번에 한 그룹만 |
| 쉬는 조건 | 옮기는 중, 구성원이 모자란 그룹, Syncing(고장 대체) 구성원, 내려간 구성원, `REPLACE_AFTER` 안에 내려간 노드(구성원이 아니어도), 의심받는 노드 | 잠깐 내려간 노드는 돌아오면 판단이 바뀐다. 고장 대체가 우선 |
| 주기 | `PLACEMENT_REBALANCE_INTERVAL`(30초). 쉬는 동안은 주기를 세지 않는다(풀리면 바로 본다) | 처음 구현은 쉬어도 주기를 셌다 — 풀린 뒤 한 주기를 그냥 기다렸다(테스트에서 찾음) |
| 속도 | `PLACEMENT_REBALANCE_RATE`(32 MiB/s, -1 무제한)를 지시에 실어 데이터 노드가 지킨다. 옮기는 작업들이 한 상한을 나눠 쓴다. 고장 대체 재복제는 무제한 | 평소 읽기·쓰기를 방해하지 않게. 고장 대체는 보호 수준이 떨어진 상태라 빨라야 한다 |
| 옮기는 동안 쓰기 | 그룹을 쓰기에서 뺀다(3-2 와 같다) | 새 구성원에도 쓰는 안은 API·주 노드가 "그룹 밖 추가 구성원"을 알아야 하고 소거 코드는 조각 번호가 자리에 묶여 있어 깔끔하지 않다. 그룹이 여럿이라 한 그룹이 잠깐(이번 E2E 15~60초) 빠져도 쓰기는 다른 그룹으로 간다 |
| 옮기는 동안 삭제 | 클러스터 맵 구성원에게만 간다(새 노드는 못 받음) | 복사 뒤 지워진 blob 의 사본은 새 노드에 남지만, 쓰레기 수집이 동기화된 구성원 **합집합**에서 목록을 뽑으므로(3-2) 다음 수집에 회수된다 |
| 표현 | 구성원 목록은 그대로, 그룹에 `Move{Position, From, To, StartedAt}`(SQLite `moves`), 맵에 `moving` | 구성원 목록·조각 순서를 건드리지 않아 API·코디네이터·Java 가 바뀌지 않는다 |
| 설정 | `PLACEMENT_REBALANCE=on`(기본 on) · `_INTERVAL=30s` · `_DRAIN=30s` · `_RATE=33554432` | 끄면 진행 중인 옮기기만 마친다 |
| 관측 | `GET /cluster` 의 `balance`: M, N, ⌈M/N⌉, max, 초과분, 과적 노드, 겹치는 쌍, m(n), 쉬는 이유 | 운영·측정용(API 는 읽지 않는다) |

### 12.4 기각한 안

- **읽기 전용 + 새 그룹**(몰린 그룹을 봉인하고 덜 쓰인 노드로 새 그룹을 만들어 새 쓰기를 보낸다): 옛 데이터의 상관 고장이 그대로다 —
  봉인된 그룹의 blob 은 여전히 같은 몇 노드에 함께 있다. 게다가 그룹이 늘어 M 이 커지므로 ⌈M/N⌉ 와 노드마다 쥔 그룹 수가 늘고,
  쏠림이 사라지는 게 아니라 번진다. 노드가 고정된 환경(14개, 늘지 않음)에서는 갈수록 나빠진다.
- **가상 노드 안정 해시**(교재 「노드 배정 서비스」, Dynamo/Cassandra 식 — 객체 → 해시 링 → 노드 k 개): 노드마다 가상 노드를 많이 두면
  부하는 고르지만 (1) blob 마다 다른 노드 묶음이 되어, 노드 둘(또는 m+1 개)을 함께 잃으면 **거의 확실히 어떤 blob 은 잃는다** —
  Copysets(Cidon et al., 2013)의 논리: 데이터 손실 확률은 "서로 다른 사본 묶음의 수"에 비례하고, 무작위·해시 배치는 그 수를 최대로 만든다.
  우리 그룹 방식은 묶음 수를 그룹 수로 묶는다. (2) 노드가 들고 날 때마다 링의 이웃 구간이 **반드시** 옮겨진다(필수 재균형) —
  우리는 그룹 주소 덕에 옮길지 말지, 언제·얼마나 빨리 옮길지를 고를 수 있다. (3) blob 주소가 (그룹, UUID) 라 메타데이터를 안 고치는
  지금 구조(10.2)를 버려야 한다.

### 12.5 E2E 결과

격리 스택(`-p minidrive-objtest`, `GATEWAY_HTTP_PORT=7410`), 대체 지연 30s, 재균형 주기 5s·기다림 10s(측정용). 쏠림은 재균형을 끈 채
(`PLACEMENT_REBALANCE=off`) 노드를 멈춰 만들고, 노드를 되돌린 뒤 배치 서비스를 `on` 으로 다시 띄워 쟀다. 옮기는 내내 boto3 가
모든 객체를 되풀이해 읽으며 MD5 를 대조했다.

**A. 기본 구성(노드 14, 복제 4 + 4+2 + 8+4, 속도 32 MiB/s)** — 200 KiB × 200(복제), 2 MiB × 20(4+2), 8 MiB × 10(8+4).
dn9·dn10 → dn13·dn14 → dn1·dn2 를 차례로 멈춰(그룹마다 견디는 손실 안에서, 대체가 끝난 뒤 다음) 남은 노드로 몰고, 여섯을 되돌렸다.

| 노드 | dn1 | dn2 | dn3 | dn4 | dn5 | dn6 | dn7 | dn8 | dn9 | dn10 | dn11 | dn12 | dn13 | dn14 | M / N / ⌈M/N⌉ | max | 초과분 |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 전 m(n) | 1 | 1 | 3 | **4** | 3 | 3 | **4** | 3 | 1 | 1 | 3 | 3 | 0 | 0 | 30 / 14 / 3 | 4 | 2 |
| 후 m(n) | 1 | 1 | 3 | 3 | 3 | 3 | 3 | 3 | 1 | 1 | 3 | 3 | 1 | 1 | 30 / 14 / 3 | **3** | **0** |

- 옮기기 2번(복제 그룹 1: dn7→dn14, dn4→dn13 — 과적 노드 둘을 다 가진 그룹, 4+2 그룹도 둘을 다 가졌지만 더 오래된 쪽),
  켠 뒤 48초에 끝. 한 번에 15.0~15.7초(기다림 10초 + 하트비트 주기). 옮긴 양 10.24 MB × 2, 복사 353 ms·513 ms(32 MiB/s 상한),
  **복구 비용 1.00**(읽은 양 = 저장한 양). 옛 노드 dn7·dn4 는 완료 직후 하트비트에서 그룹 1 의 blob 50개를 지웠다.
- 그동안 읽기 **11,270 / 11,270 바이트 일치**, 오류 0. 이어서 같은 스택에서 Mini Drive 통합 17종(LLM 제외) 통과, 게이트웨이 스모크 11/11.
- 14노드 구성에서는 고장 대체가 겹침을 만들지 않았다 — `pickNodes` 가 함께 든 횟수를 먼저 보고, 후보가 8개 이상이라 피할 곳이 있다.

**B. 3-3 의 상황(노드 6, 복제 그룹 4개만, 속도 32 MiB/s)** — 200 KiB × 200. dn1·dn2 를 멈추고, 대체가 끝난 뒤 dn3 을 멈추자
네 그룹이 모두 dn4·dn5·dn6 에 모였다(3-3 E2E 와 같은 모양). 셋을 되돌렸다.

| 노드 | dn1 | dn2 | dn3 | dn4 | dn5 | dn6 | M / N / ⌈M/N⌉ | max | 초과분 | 겹침(쌍 / 초과분) |
|---|---|---|---|---|---|---|---|---|---|---|
| 전 m(n) | 0 | 0 | 0 | **4** | **4** | **4** | 12 / 6 / 2 | 4 | 6 | 6 / 12 |
| 후 m(n) | 2 | 2 | 2 | 2 | 2 | 2 | 12 / 6 / 2 | **2** | **0** | **0 / 0** |

- 옮기기 **6번**(초과분 6 이라 최소 6번이 필요하다 — 최소로 끝났다), 켠 뒤 약 2분. 한 번에 15.0~19.9초, 각 10.24 MB·286~358 ms,
  복구 비용 1.00. 끝난 묶음 {dn2,dn1,dn6} {dn4,dn3,dn6} {dn5,dn3,dn1} {dn2,dn5,dn4} — 어느 두 그룹도 노드를 둘 이상 공유하지 않는다.
  옛 노드는 옮긴 그룹마다 사본을 지웠다(dn4·dn5·dn6 이 둘씩).
- 그동안 읽기 **27,400 / 27,400 바이트 일치**.
- **새로 안 것**: 쏠림은 고장 뒤에만 생기지 않는다. 6노드에 그룹 4개를 처음 만들 때부터 겹침이 2쌍이었다(그룹 1·3 이 dn1·dn4,
  2·4 가 dn3·dn5 공유) — 하나씩 고르는 `pickNodes` 는 앞의 선택을 되돌리지 못한다. 겹침 없는 배치({1,2,3},{1,4,5},{2,4,6},{3,5,6})가
  있으므로 재균형이 켜져 있으면 이것도 풀린다.

**C. 소거 코드 옮기기(노드 14, 복제 1 + 4+2 × 2 + 8+4, 속도 1 MiB/s)** — 소거 코드 그룹이 과적을 쥐도록, 노드 12개로 그룹을 만든 뒤
(M = 27, ⌈27/12⌉ = 3) dn13·dn14 를 붙였다 → ⌈27/14⌉ = 2 로 기준선이 내려가 m = 3 인 dn1·dn2·dn7 이 과적(노드가 늘 때의 경우).

| 노드 | dn1 | dn2 | dn3–dn6 | dn7 | dn8–dn12 | dn13 | dn14 | M / N / ⌈M/N⌉ | max | 초과분 |
|---|---|---|---|---|---|---|---|---|---|---|
| 전 m(n) | **3** | **3** | 2 | **3** | 2 | 0 | 0 | 27 / 14 / 2 | 3 | 3 |
| 후 m(n) | 2 | 2 | 2 | 2 | 2 | 1 | 2 | 27 / 14 / 2 | **2** | **0** |

| 옮기기 | 부호 | 직접 복사 / 재구성 | 저장 / 읽은 양 | 복구 비용 | 걸린 시간(복사 / 전체) |
|---|---|---|---|---|---|
| 그룹 3 자리 3 dn2→dn14 | 4+2 | 10 / 0 | 5.24 / 5.24 MB | **1.00** | 4.96 s / 16.1 s |
| 그룹 2 자리 1 dn7→dn14 | 4+2 | 10 / 0 | 5.24 / 5.24 MB | **1.00** | 4.97 s / 20.0 s |
| 그룹 4 자리 0 dn10→dn13, **복사 도중 dn10 강제 종료**(10초 뒤 재기동) | 8+4 | 6 / 4 | 10.49 / 40.89 MB | 3.90(직접 1배 × 6 + 재구성 8배 × 4 + 끊긴 조각) | 40.5 s / 57.2 s |
| 그룹 1 dn2→dn14, 복사 도중 dn2 강제 종료 | 복제 | — | 40.96 / 40.96 MB(이어서 175개) | 1.00 | — / 67.8 s |

- 소거 코드도 옛 노드가 살아 있으면 **복구 비용 1.00** — 같은 조각을 재구성으로 만들면 4+2 는 4.00, 8+4 는 8.00 이다(10.12).
- 옛 노드가 죽은 8+4 옮기기에서 데이터 노드는 그 blob 부터 재구성으로 넘어가 나머지 넷을 다른 조각 8개로 만들었다. 결과 조각은 읽기로 확인.
- 복제 옮기기는 옛 노드가 죽으면 작업이 실패하고 다음 하트비트에 다시 시작한다. 배치 서비스가 다운을 알기 전(15초)이면 출처가 그대로라
  옛 노드가 돌아오거나 다운으로 판정될 때까지 기다린다 — 이번엔 10초 뒤 돌아와 받은 25개를 건너뛰고 175개를 이었다.
- 이 단계의 네 번의 쏠림·옮기기 동안 읽기 20,930 · 21,390 · 18,400 · 20,700 건 **모두 바이트 일치**, 오류 0.

**E2E 가 찾아낸 것**(모두 고침):
1. **복사 도중 옛 노드가 죽으면 본문 읽기가 30초 멈췄다.** 컨테이너가 사라져 RST 도 오지 않고, 클러스터 전송은 연결 시간(2초)만 묶는다
   (06:17:39 강제 종료 → 06:18:09 `connection reset`). → 재복제 본문(직접 복사·재구성·복제 복사)에 진행 감시: 10초 동안 한 바이트도
   오지 않으면 끊는다(`TestMoveDoesNotHangOnStalledOldMember`).
2. 출처가 의심받아(`/suspect`) 지시의 출처가 바뀌면 재복제 작업이 **조용히 취소**되어 그때까지 옮긴 양·복구 비용을 잴 수 없었다
   → 중단·실패 로그에도 그때까지의 양을 남긴다.
3. (테스트) 겹침을 쌍의 수로 세면 세 노드를 다 공유하는 두 그룹은 한 자리를 옮겨도 나아진 것으로 보이지 않는다 → 겹침 초과분(공유 − 1).
4. (테스트) 쉬는 동안에도 주기를 세면 풀린 뒤 한 주기를 그냥 기다린다 → 쉬는 동안은 세지 않는다.
5. (설계 검토) 그룹을 쓰기에서 빼도 진행 중인 쓰기는 옛 구성원에 들어간다 → 기다림(drain) 뒤에 복사.

### 12.6 남은 한계

- 기준선은 위쪽만 본다: m(n) ≤ ⌈M/N⌉ 이면 덜 쓰인 노드가 있어도 옮기지 않는다(A 의 끝: m = 1 인 노드 여섯과 3 인 노드 여덟).
  모두 기준선 안이라 "피할 수 있는 과적"은 없지만, 복구 부하는 m = 3 인 노드에 더 간다. 아래쪽(⌊M/N⌋)까지 맞추려면 옮기기가 늘어난다 — 지금은 하지 않는다.
- 고르기는 탐욕(한 번에 가장 나은 한 자리)이라 최소 옮기기 수를 보장하지 않는다(B 는 최소였다). 한 번 옮겨서 나아지지 않고 두 번에야
  나아지는 배치는 풀지 못한다.
- 소거 코드 그룹끼리의 공유(4+2 와 8+4 가 여러 노드를 함께 씀)는 재균형 대상이 아니다. 넓은 그룹의 상관 고장은 부호(m)로 견딘다.
- 옮기는 동안 그 그룹은 쓰기에서 빠진다(이번 E2E 15~68초). 복제 그룹이 하나뿐인 구성에서는 그동안 작은 blob 이 소거 코드 그룹으로 간다.
- 옮기는 동안의 삭제는 새 노드에 가지 않는다 — 다음 쓰레기 수집(합집합)이 회수할 때까지 사본이 남는다.
- ~~복제 옮기기의 출처 바꾸기는 배치 서비스가 옛 노드의 다운·의심을 알아야 일어난다(최대 15초). 읽기 경로의 의심 보고(3-7 예정)가 들어오면 짧아진다.~~
  → **3-7 에서 해소**(13절): 옮겨 받는 노드가 출처에 닿지 못하거나 본문이 멈추면 스스로 알린다.
  E2E(복제 옮기기 도중 옛 노드 `docker kill`)에서 출처가 바뀌기까지 11.0초 → 1.3초.
- 속도 상한은 노드 하나 안에서만 나눠 쓴다(옮기기가 한 번에 하나라 지금은 노드 하나뿐). 재구성으로 넘어가면 상한은 저장 쪽 기준이라 읽는 양은 k배다.
- 배치 서비스는 여전히 한 대다(10.1). 옮기기 상태는 SQLite 에 남아 재기동 뒤 이어진다(단위 테스트).

**교재 ↔ 구현**:

| 교재(9장·관련) | 우리 구현(파일:함수) |
|---|---|
| 「노드 배정 서비스」 — 안정 해시(가상 노드)로 객체를 노드에 배정, 노드가 들고 나면 이웃 구간이 옮겨진다 | 해시 대신 복제 그룹(10.2). 쏠림은 선택적·점진적 옮기기로 푼다 `placement/rebalance.go`: `planMove`, `startMove`, `completeMove` (12.4 에 기각 이유) |
| Haystack Directory — 논리 볼륨 → 물리 볼륨 대응을 관리, 쓰기 가능/읽기 전용 표시, 부하를 보고 배정 | 배치 서비스의 그룹 → 구성원 대응 `service.go`: `Group`, `writable`(옮기는 중이면 쓰기에서 뺌), `Assign`; 쏠림 평가 `rebalance.go`: `assess`, `BalanceView` |
| 장애 도메인·사본 묶음(Copysets) | 받는 노드 조건 `moveTargets`(zone·옛 사본), 겹침 `assess`·`createsOverlap` |
| 복구(재복제·재구성)의 비용 | 계획된 대체는 1배: `datanode/internal/cluster/sync.go`: `moveShard`(조각 직접 복사, 끊기면 `rebuildShard`), 속도 `throttle`, 진행 감시 `guardStall` |
| 「이 그룹은 이제 네 것이 아니다」(3-2) | `repair.go`: `instructionsFor`(`drop_groups`), `markSynced` → `completeMove` |

## 13. 3-7 — 읽기 실패도 의심으로 알린다: 확인 탐침 (`feat/objstore-read-suspect`)

3-3·3-4 E2E 가 찾은 느린 읽기의 뿌리는 하나다: 노드가 멈춘 뒤 다운 판정(하트비트 없음 15초)까지 클러스터 맵은 그 노드를
살아 있다고 보고, 요청마다 그 노드를 코디네이터로 고르거나(연결 제한 2초) 코디네이터가 그 조각을 열려다 2초를 기다린 뒤 복원한다.
앞 요청이 배운 사실이 다음 요청에 전달되지 않는다. 3-1 부터 있던 `/suspect`(빠른 실패 보고)는 **쓰기 경로만** 불렀다.
3-7 은 읽기 경로와 데이터 노드도 알리게 하되, 보고만 믿지 않고 배치 서비스가 직접 확인한 뒤 표시한다.

### 13.1 흐름

```
API 읽기 ──(구성원 연결 실패)──┐           배치 서비스                         데이터 노드 X
코디네이터 ─(조각 노드 연결 실패)┼─ POST /suspect ─▶ 같은 X 의 탐침이 진행 중? ─ 예 ─▶ 그 결과를 함께 기다림
재복제·옮기기 ─(출처 실패·본문 멈춤)┘ {urls, reporter}   │ 아니오
   (비동기, 같은 대상 5초에 한 번)                      └▶ GET X/health (최대 1초) ──▶ 닿음: 표시 안 함
                                                                         └▶ 못 닿음: SuspectedAt = 탐침 시작 시각
API: 응답을 받은 뒤 클러스터 맵을 새로 받는다 → X 는 readable 순서 뒤, 소거 코드면 X-Objstore-Shards-Unavailable 힌트
X 의 다음 하트비트(LastSeen > SuspectedAt) → 의심 해제
```

### 13.2 결정 표

| 결정 | 고른 것 | 이유 |
|---|---|---|
| 누가 알리나 | API(읽기 `open` 이 구성원에 닿지 못할 때, 코디네이터가 알려 준 조각 노드), 데이터 노드 코디네이터(조각 노드에 닿지 못할 때 — **복원에 성공해 200 을 줄 때도**), 재복제·옮기기(출처 목록·복사·조각 읽기 실패, 출처 하나에서 받는 본문이 10초 멈춤) | 실패를 처음 보는 곳이 알린다. 코디네이터의 실패는 API 가 보지 못한다(200 이 왔으므로) — 그래서 코디네이터가 직접 알리고 응답 헤더 `X-Objstore-Unreachable` 에도 실어 API 가 맵을 새로 받게 한다 |
| 무엇을 실패로 보나 | **연결 실패만**(이름 풀이·연결·헤더 전 끊김 — Go `ecio.UnreachableError`, Java `status() == 0`) | 404·503·다른 자리 조각은 노드가 살아서 답한 것이다. 소거 코드 코디네이터의 503(조각을 모을 수 없음)은 확정 답이라 알리지 않는다. 부른 쪽이 그만둔 것(ctx 취소)도 뺀다 |
| 확인 탐침 | 배치 서비스가 대상의 `/health` 를 `PLACEMENT_PROBE_TIMEOUT`(1초) 안에 찔러 보고 **자기도 닿지 못할 때만** 표시 | SWIM 의 간접 탐침과 같은 발상. 보고자 쪽 한 방향만 끊긴 경우·고장 난 보고자가 멀쩡한 노드를 쓰기에서 빼지 못하게 한다(8+4 는 구성원 하나만 의심받아도 쓰기에서 빠진다) |
| 탐침 합치기 | 노드마다 진행 중인 탐침은 하나, 그 사이 보고는 결과를 함께 기다린다 | 장애 순간 API·여러 코디네이터의 보고가 한꺼번에 온다(E2E: dn6 과 api 가 같은 밀리초에) |
| 동기 대 비동기 | 탐침을 **보고 요청 안에서(동기로)** 기다린다(최대 1초) | 보고자는 이미 비동기로 보내므로 붙잡혀도 읽기는 늦지 않는다. 대신 API 는 응답 직후 맵을 받으면 표시가 반영돼 있다 — 비동기면 언제 다시 받아야 할지 모른다 |
| 표시 시각 | 탐침을 **시작한** 시각. 탐침 도중 하트비트가 오면 표시하지 않는다 | 기존 규칙(`suspected = SuspectedAt > LastSeen`)을 그대로 쓴다. E2E 에서 실제로 났다: 멈춘 노드를 읽기 직후 되살리자 탐침은 실패했지만 그 사이 하트비트가 와서 표시하지 않았다 |
| 보고 방식 | 비동기·최선 노력(Go 고루틴, Java 가상 스레드). 실패는 로그만 | 읽기 응답을 늦추지 않는다. 배치 서비스가 죽어 있어도 읽기는 정상(단위 테스트: 답하지 않는 배치 서비스) |
| 중복 억제 | 보고자마다 같은 대상은 5초에 한 번(`suspect.DefaultCooldown`, `SuspectReporter.DEFAULT_COOLDOWN`) | 장애 동안 요청마다 보고가 쏟아지지 않게. 하트비트 주기(5초)와 맞춰, 한쪽만 끊긴 상황에서도 탐침은 보고자마다 5초에 한 번 |
| 효과 범위 | **지금 그대로**: 쓰기 배정에서 뺌(`writable`), 맵의 `suspect` → API 읽기 순서 뒤·소거 코드 힌트, 재복제·옮기기 출처에서 뺌(`syncSource`, `moveInstruction`). 다음 하트비트로 해제 | 의심은 "지금 이 노드에 기대지 말라"는 단기 신호다. **대체(재복제)는 하트비트가 `PLACEMENT_REPLACE_AFTER` 넘게 없을 때만**(`replaceLostMembers` 는 `LastSeen` 만 본다, 테스트 `TestSuspicionNeverTriggersReplacement`). 재균형은 의심을 보면 **쉬고**(3-6 `rebalancePaused`) 받을 노드 후보에서 뺄 뿐, 의심이 옮기기를 일으키지는 않는다 |
| 옮기기의 출처 바꾸기 | 3-6 의 `moveInstruction` 이 이미 `!suspected(from)` 일 때만 옛 노드를 출처로 준다 — 확인만 했다 | 이번 개선이 노리는 것: 옛 노드가 죽으면 다운 판정(15초)이 아니라 확인된 의심으로 출처가 바뀐다 |
| 쓰기 실패: 그룹 쉼 | API 쓰기 실패(주 노드가 돌려준 `failed_replicas` 또는 주 노드 연결 실패) 보고에 `"group": id` 를 싣는다. 배치 서비스는 **탐침과 상관없이** 그 그룹을 `PLACEMENT_WRITE_COOLDOWN`(기본 5초) 동안 `writable` 에서 뺀다(`CoolGroup`, 메모리만). 노드 의심은 여전히 탐침이 실패할 때만. 끝나면 저절로 돌아오고, 또 실패하면 다시 건다(지수 백오프 없음) | 주·부 사이만 끊기면 탐침은 성공하지만 그 그룹의 쓰기는 실패한다 — 그룹 안의 연결 문제는 노드 의심으로 표현할 수 없다. 쉼은 쓰기 배정에만 쓴다(읽기·대체·재균형은 보지 않는다). 읽기 경로 보고에는 그룹이 없어 쉼을 걸지 않는다 |
| 인증·보고자 | 기존 클러스터 토큰. 본문 `{"urls":[...], "reporter":"dn3"}`(API 는 `"api"`), 배치 서비스가 보고마다 `reporter`·결과·합류 여부를 로그 | 고장 난 보고자를 로그로 찾을 수 있게 |

**같이 고친 것(E2E 에서 찾음)** — 요청 하나 안에서 닿지 못한 노드를 다시 기다리지 않는다:
- 코디네이터: 데이터 조각을 하나 읽고 나면 이번 요청에서 닿지 못한 조각 번호를 힌트에 더한다(`unreachableSet.addShardsTo`).
- API: 소거 코드 읽기에서 앞 구성원(코디네이터 후보)에 닿지 못했으면 다음 코디네이터에 보내는 힌트에 그 조각 번호를 더한다(`ShardRoute.withUnreachable`).
- 기억은 요청 하나 안에서만이다 — 요청을 넘는 기억은 의심 보고(확인을 거친 중앙의 판단)가 맡는다.

### 13.3 기각·보류한 안

| 안 | 왜 아닌가 |
|---|---|
| 보고를 그대로 믿고 표시(3-1 의 쓰기 경로 방식을 읽기에도) | 가장 단순하지만, 보고자 하나와 대상 사이만 끊긴 경우·고장 난 보고자가 멀쩡한 노드를 쓰기에서 뺀다. 8+4 는 구성원 하나만 의심받아도 그룹 전체가 쓰기에서 빠진다. 탐침 비용(1초, 노드마다 하나)이 싸다 |
| 노드별 실패 기억(서킷 브레이커) — API·데이터 노드가 각자 "X 는 N 초간 건너뛴다" | **보류**. 보고자마다 따로 배워야 하고(노드 14개 + API), 열고 닫는 시점·반쯤 열기를 각자 정해야 하며, 한쪽만 끊긴 경우를 확인할 길이 없다. 중앙의 확인된 의심은 맵 한 번으로 모두에게 퍼진다. 다만 한쪽만 끊긴 경우의 2초는 이것으로만 줄일 수 있다(13.5) — 그때 다시 본다. 요청 하나 안의 기억은 상태가 없어 이 문제가 없으므로 넣었다 |
| 다운 판정 단축(`PLACEMENT_NODE_TIMEOUT` 15초 → 5초 등) | 하트비트 주기(5초)와 붙어 GC 멈춤·잠깐의 네트워크 흔들림이 다운이 된다. 다운은 의심보다 무겁다(재균형 쉼, 대체 대기 시작). 그리고 하트비트 주기 아래로는 못 내린다 — 의심 보고는 실패를 본 순간부터 1초 안에 표시한다 |
| 탐침을 비동기로(보고에 바로 답하고 뒤에서 확인) | 보고 요청은 빨라지지만 API 가 언제 맵을 다시 받아야 표시가 보일지 모른다. 보고자는 어차피 비동기라 동기 탐침의 대기가 읽기에 닿지 않는다 |
| 의심을 대체 판단에 쓰기(의심이 오래 가면 대체) | 하지 않는다(사용자 합의). 의심은 한 번의 탐침에 기댄 단기 신호다. 대체는 데이터를 통째 복사하는 무거운 결정이라 하트비트(노드가 스스로 살아 있다고 말하는 것)만 본다 |

### 13.4 E2E 결과

격리 스택(`-p minidrive-objtest`, `GATEWAY_HTTP_PORT=7410`), 노드 14개(복제 4 + 4+2 + 8+4, 3-4 와 같은 구성), 재균형 끔.
200 KiB × 80(복제), 2 MiB × 20(4+2), 8 MiB × 20(8+4)을 boto3 로 쓴 뒤, 그룹의 **주 노드**(API 가 먼저 고르는 코디네이터)를
`docker stop` 하고 **바로** 그 그룹의 객체 20개를 차례로 GET(재시도 없음)·MD5 대조했다. "전"은 main(cbd9f2b) 이미지, "후"는 이 브랜치.
읽기는 모두 20/20 바이트 일치.

| 멈춘 것 | 전: 합계 | 전: 느린 요청(> 1초) | 후: 합계 | 후: 느린 요청 |
|---|---|---|---|---|
| 8+4 주 노드 dn4 | 18.55 초 | 4개(각 4.1~4.2초 — 다운 판정 전까지) | **5.70 초** | 2개(2.1초, 2.1초) |
| 8+4 조각 넷 dn4·dn6·dn12·dn9(3-4 의 측정) | 44.64 초 | 1개 **42.4초** | **12.88 초** | 1개 **10.4초** |
| 4+2 주 노드 dn2 | 13.39 초 | 5개(4.7초 + 2.0초 × 4) | **3.19 초** | 1개(2.6초) |
| 복제 그룹 주 노드 dn13 | 2.80 초 | 1개(2.6초) | 2.75 초 | 1개(2.6초) |

- **전**에는 다운 판정(마지막 하트비트 + 15초)이 날 때까지 요청마다 같은 값을 치렀다. 8+4 조각 넷 손실은 첫 요청 하나가 42초였다 —
  API 가 죽은 구성원 넷에 2초씩(8초), 코디네이터가 데이터 조각 넷마다 직접 읽기·복원에서 같은 죽은 노드들에 2초씩(노드마다 4번, 32초).
  그 42초 동안 다운 판정이 나서 나머지는 빨랐다.
- **후**: 요청 안의 기억(13.2 끝)이 42.4초 → 10.4초(API 가 넷에 2초씩 8초 + 코디네이터는 힌트로 바로 복원), 의심 보고가 나머지를 맡는다 —
  배치 서비스 로그에 보고(`reporter` dn6·api), 탐침 실패(1초 — 멈춘 컨테이너 이름 풀이), 의심 표시가 첫 요청 끝에서 1초 안에 찍혔다.
  8+4 한 노드에서 둘째 요청이 아직 느린 것은 보고·탐침(1초)·맵 다시 받기가 끝나기 전에 시작했기 때문이다.
- **복제는 전후가 같다** — 이 환경에서는 JVM 이 이름 풀이 실패를 10초 기억해(`networkaddress.cache.negative.ttl`) API 쪽 실패가 둘째 요청부터
  즉시 났다. 같은 이유로 4+2·8+4 의 "후"도 일부는 이 캐시 덕이다(API 가 즉시 실패 → 요청 안 힌트 → 코디네이터가 바로 복원). 이름이
  풀리는 장애(호스트가 꺼짐, 연결 제한 2초)에서는 의심 표시가 그 역할을 한다. 코디네이터(Go)는 이 캐시가 없다.

**한쪽만 끊긴 경우** — dn2(4+2 주 노드·코디네이터)의 네트워크 이름공간에서 dn8(조각 1)로 가는 패킷만 버렸다(`iptables -j DROP`).
4+2 객체 20개 GET: 20/20 바이트 일치, 요청마다 2.0초(코디네이터가 dn8 연결 제한 후 복원). dn2·api 가 dn8 을 5~6초 간격으로 알렸고
배치 서비스는 매번 `의심 보고를 받았지만 배치 서비스는 닿는다 — 의심하지 않는다`. dn8 은 의심받지 않았고 dn8 이 든 그룹 5·6 은 쓰기 가능 그대로.
**가짜 보고**(`curl` 로 `{"urls":[dn5, dn7], "reporter":"fake-e2e"}` 세 번): 매번 `{"suspected":0}`(3 ms), 맵 변화 없음, 토큰 없으면 401.

**쓰기: 주 → 부만 끊김(그룹 쉼)** — 새 스택마다 4+2 그룹의 주 노드 이름공간에서 조각 1 노드로 가는 패킷만 버리고(`iptables -j DROP`, 끝나고
지운 뒤 규칙 0 확인) 2 MiB × 20 을 차례로 PUT(재시도 없음). 성공한 것은 모두 다시 읽어 바이트 일치.

| 이미지 | 실패 | 합계 | 실패한 요청 | 의심받은 노드 | 성공한 쓰기가 간 곳 |
|---|---|---|---|---|---|
| main(확인 없는 노드 의심) | 2 / 20 | 9.66 초 | 4.1 초씩(첫째, 17째 — 하트비트가 의심을 풀자 다시) | 없음(끝난 뒤 하트비트로 풀림) | 복제 그룹 |
| 이 브랜치, 그룹 쉼 전(83e5135) | **20 / 20** | **81.73 초** | 전부 4.1 초 | 없음 | — |
| 이 브랜치(그룹 쉼) | 1 / 20 | 5.88 초 | 4.2 초(첫째) | 없음 | 8+4 그룹 |

- 그룹 쉼은 노드를 의심하지 않으므로 그 노드가 든 다른 그룹(8+4)은 계속 쓴다 — main 은 노드를 의심해 8+4 도 빠져 복제 그룹으로 갔다.

**3-6 옮기기 도중 옛 노드 죽이기** — 별도 스택: 노드 3개에 복제 그룹 2개(소거 코드 없음)를 만들고 200 KiB × 200 을 쓴 뒤 노드 3개를 더 붙여
재균형(주기·기다림 5초, 속도 1 MiB/s)을 일으켰다. 그룹 1 의 dn3 → dn6 옮기기가 복사를 시작한 뒤 dn3 을 `docker kill`.

| | 강제 종료 → 첫 실패 | 출처가 바뀐 시각(강제 종료부터) | 이어서 받은 양 |
|---|---|---|---|
| 전(main) | 2.0 초(다음 blob 연결 실패) → 다음 하트비트에 **같은 출처로** 다시 시작해 또 실패(2.0초) | **11.0 초**(dn3 다운 판정 뒤 하트비트) | 46개 건너뛰고 54개, 10.5초 |
| 후 | 0.06 초 → 보고 → 탐침 실패(연결 거절) → 의심 | **1.3 초**(다음 하트비트) | 45개 건너뛰고 55개, 10.7초 |

- 끝난 뒤 200개를 15초 동안 되풀이해 읽어 2,176 / 2,176 바이트 일치.
- 이번 두 번은 강제 종료가 blob 사이에 걸려 연결 실패로 바로 드러났다. 본문 도중에 걸리면 진행 감시(10초, 3-6)가 끊은 뒤 알린다 —
  그때 출처 바꾸기는 10초 + 하트비트 주기다(읽기가 같은 노드를 먼저 알리면 그보다 빠르다: 지시가 바뀌면 작업을 취소하고 새 출처로 다시 시작).
- 이어서 같은 브랜치 이미지로 Mini Drive 통합 17종(LLM 제외)·게이트웨이 스모크 11/11 통과. (preview 는 처음에 실패했는데, 한쪽 끊김
  실험의 `iptables` 규칙이 dn2 이름공간에 남아 4+2 쓰기가 dn8 조각을 못 보낸 것이었다 — 규칙을 지우고 다시 돌려 통과.)

**E2E 가 찾아낸 것**(고침):
1. **한 요청 안에서 같은 죽은 노드를 거듭 기다렸다**(8+4 조각 넷 손실 첫 요청 42초) → 코디네이터·API 가 요청 안에서 닿지 못한 조각을 힌트로 넘긴다
   (`TestCoordinatorRemembersUnreachableShardsWithinOneRequest`: 죽은 노드마다 연결 시도 4번 → 1번).
2. (측정 함정) 바로 앞 측정의 낡은 맵(5초 캐시)이 남아 있으면 다음 측정이 실제보다 빠르게 나온다 — 측정 사이에 맵이 회복된 뒤 읽기를 몇 번 돌려 캐시를 갈았다.

### 13.5 남은 한계

- **한쪽만 끊긴 경우는 요청마다 2초를 그대로 낸다**(E2E 4+2: 요청마다 2.0초). 멀쩡한 노드를 의심하지 않으니 힌트도 없다. 줄이려면
  보고자 쪽의 노드별 실패 기억(서킷 브레이커, 13.3 보류)이 필요하다.
- ~~**쓰기 경로의 동작이 바뀌었다**: 3-1 부터 쓰기 실패는 확인 없이 의심을 걸어 다음 하트비트(≤ 5초)까지 그 그룹을 쓰기에서 뺐다. 이제는 탐침을 거치므로,
  주 노드 → 부 노드 사이만 끊긴 경우에는 그 그룹이 쓰기 배정에 남아 쓰기가 계속 실패한다.~~ → **해소(그룹 쉼)**: 쓰기 실패 보고에 그룹 id 를 실어
  배치 서비스가 탐침과 상관없이 그 그룹을 `PLACEMENT_WRITE_COOLDOWN`(5초) 동안 쓰기 배정에서 뺀다. 고치기 전 이 브랜치는 E2E 에서 쓰기
  20/20 실패(81.7초)였다 — 단위 테스트가 놓친 회귀(아래 표).
- 탐침은 멈춘 컨테이너에 대해 대개 제한 시간(1초)을 다 쓴다(이름 풀이). 그 1초와 맵을 다시 받기 전 사이에 시작한 요청은 여전히 느리다(8+4 의 둘째 요청).
- `/health` 는 저장소 핑일 뿐 데이터 경로가 아니다. 연결은 받지만 답하지 않는 노드(멈춘 프로세스·회색 장애)는 "닿지 못함"이 아니라 응답 헤더 제한(5분)까지 기다린다 — 이번 범위 밖.
- 코디네이터가 처음 보는 죽은 노드 여럿을 한 번의 복원에서 만나면 여전히 하나씩 2초를 쓴다(복원은 조각을 차례로 연다). 같은 요청의 다음 조각부터만 건너뛴다.
- 의심은 메모리에만 있다 — 배치 서비스가 재기동하면 잊는다(하트비트 시간 초과는 그대로 동작).
- JVM 의 이름 풀이 실패 기억(10초)은 반대 방향으로도 작동한다: 멈췄던 노드가 돌아와도 API 는 최대 10초 그 이름을 못 푼다(3-7 이전부터 있던 것, 이번에 관찰).
- 보고자마다 5초 억제라 한쪽만 끊긴 상황에서 배치 서비스는 (보고자 수 ÷ 5초) 만큼 탐침을 돈다 — 노드 14개 규모에선 무시할 만하다.

**교재 ↔ 구현**:

| 교재(9장·관련) | 우리 구현(파일:함수) |
|---|---|
| 하트비트 — 데이터 노드가 배치 서비스에 주기적으로 상태를 보내고, 일정 시간(15초) 없으면 다운 | `datanode/internal/cluster/heartbeat.go`: `Reporter.Run`; `placement/service.go`: `Heartbeat`, `isUp`(`PLACEMENT_NODE_TIMEOUT`) |
| (교재 밖) 데이터 경로의 실패 보고 | API `adapter/out/cluster/SuspectReporter.java`·`ClusterBlobStore.open`; 데이터 노드 `datanode/internal/suspect`, `server/erasure.go`: `reportingFetcher`, `cluster/sync.go`: `do`·`reporting`·`guardStall` |
| (교재 밖) 쓰기 실패한 그룹을 잠깐 쉬게 함 | `placement/service.go`: `CoolGroup`, `writable`; API `ClusterBlobStore.put` → `PlacementClient.reportWriteFailure` |
| (교재 밖) SWIM 의 간접 탐침 — 실패를 본 쪽만 믿지 않고 제3자가 확인 | `placement/suspect.go`: `Report`, `confirm`(탐침 합치기), `probe`(`/health`, `PLACEMENT_PROBE_TIMEOUT`) |
| 장애 노드를 피해 읽기·쓰기 | 맵의 `suspect` → `ClusterMap.readable`·`shardRoute`(힌트), `writable`, `syncSource`·`moveInstruction` |

## 14. 정리 — object_mapping 은 왜 B+ 트리(SQLite)인가 (2026-12-10 논의)

교재 「데이터 노드의 파일 배치 › 객체 찾기」(표 3)와 토론거리 3 「object_mapping 에 SQLite(B+ 트리)가 맞나」의 답.
제품별 내용은 논의 시점의 일반 지식 기준이며 버전별 세부는 다를 수 있다.

### 14.1 먼저 짚을 것 — 교재의 "WAL" 은 비유다

- 「여러 작은 객체를 큰 파일 하나에」의 "개념은 WAL 과 같다"는 **끝에 이어 쓰기만 한다**는 쓰기 방식을 빌린 말이다.
  핵심은 **작은 객체 여러 개를 큰 파일(볼륨) 하나에 차곡차곡 모은다** — 객체마다 파일을 만들면 inode·디렉터리가 감당이 안 된다.
- 볼륨 파일은 로그 구조 저장(log-structured)이지만 WAL 은 아니다. WAL 은 본 저장소에 반영하기 **전에** 먼저 적는
  임시 기록이고(뒤따르는 본 저장소가 있다), 볼륨 파일은 쓰는 순간 그 자리가 최종이다.
- 우리 데이터 노드의 진짜 WAL 은 SQLite 의 `data.db-wal` 하나이고, 거기엔 **색인(매핑)** 이 적힌다. 객체 바이트는 WAL 을
  거치지 않고 볼륨 파일에 바로 간다(중간에 죽으면 커밋 안 된 꼬리를 잘라 낸다, 3.x·11절).
- 객체가 **쪼개지는** 곳은 따로다 — 멀티파트(세그먼트, 메타데이터가 순서를 기억)와 소거 코드(조각, 코디네이터가 모으고 복원).

### 14.2 색인이 하는 일 (우리 작업 성격)

| 작업 | 특징 |
|---|---|
| 읽기 | UUID 로 위치 하나 찾기(점 조회) — 가장 많다 |
| 쓰기 | blob 하나에 한 줄. UUID 가 무작위라 키 순서가 없다 |
| 갱신 | 압축이 needle 을 옮길 때 위치 수정, 삭제 표시 |
| 범위 훑기 | GC·재복제·스크러버·재균형이 그룹별로 목록을 훑는다 |
| 크기 | 한 줄 ~100 B. 노드당 수천~수만 개(100만 개여도 ~100 MB) → **메모리에 다 들어간다** |

### 14.3 다른 엔진은 왜 B+ 트리를 안 골랐나 — 세 갈래

| 선택 | 고른 이유 | 언제 맞나 | 대표 |
|---|---|---|---|
| **메모리 해시** + 색인 파일 | "사진 한 장 = 디스크 접근 한 번". 디스크 B+ 트리면 색인 읽기에 접근이 한 번 더 든다. 점 조회뿐이라 순서 불필요, 항목을 수십 바이트로 줄여 전부 메모리에 | 점 조회만, 색인이 메모리에 들어갈 때 | Haystack, SeaweedFS(기본. 메모리가 모자라면 LevelDB=LSM 색인 선택 가능) |
| **LSM** | 색인이 메모리를 넘는다(디스크당 조각 수억 개). B+ 트리는 100 B 를 고치려 4~16 KB 페이지를 다시 쓰고(쓰기 증폭), 무작위 키면 매번 다른 페이지 — HDD 에선 느리고 SSD 에선 수명을 깎는다. LSM 은 모았다가 순차로 한꺼번에 쓴다 | 색인이 메모리를 넘고 작은 쓰기가 끝없이 들어올 때 | Amazon S3 ShardStore, Ceph BlueStore(RocksDB — 잘게 쪼개진 메타데이터가 대량으로 바뀜, 작은 쓰기를 RocksDB WAL 에 먼저 적음) |
| **파일 시스템에 맡김** | 색인을 직접 만들지 않으려고. 객체마다 디렉터리·`xl.meta`, 작은 객체는 `xl.meta` 에 인라인. **결과적으로 B+ 트리를 쓴다** — XFS 는 디렉터리·익스텐트를 B+ 트리로, ext4 도 디렉터리에 트리 색인 | 단순함 우선, 압축·GC·색인 관리를 없애고 싶을 때 | MinIO, RustFS |

**핵심**: B+ 트리가 나빠서 피한 게 아니다. 그들의 규모·하드웨어에서는 B+ 트리의 약점 —
① 페이지 단위 쓰기 증폭, ② 메모리를 넘는 색인의 무작위 디스크 접근 — 이 결정적이었다.

### 14.4 우리는 왜 B+ 트리가 맞나

1. **약점이 드러나지 않는다.** 색인이 메모리(페이지 캐시)에 다 들어가므로 무작위 페이지 접근 비용이 거의 없다.
2. **범위 훑기가 필요하다.** 그룹별 목록(GC·재복제·스크러버·재균형)은 정렬된 B+ 트리가 잘하고, 메모리 해시는 못한다.
3. **3-5 에서 찾은 병목은 B+ 트리 탓이 아니다.** 작은 쓰기 상한(~123 MB/s, 초당 ~620 건)은 **커밋마다 하는 fsync** 때문이다.
   LSM 이 쓰기에 강한 큰 이유도 "여러 쓰기를 묶어 fsync 한 번" 인데, 그건 SQLite 에서도 **그룹 커밋**으로 똑같이 된다.
   → 공정한 비교는 "SQLite 대 LSM" 이 아니라 **"SQLite + 그룹 커밋 대 LSM"**.
4. **토론거리 3 의 기준으로도 유리하다.** 색인이 메모리에 들어가면 선택 기준은 읽기 속도가 아니라 충돌 복구·압축 중 위치 갱신·
   운영 단순함이고, SQLite 는 트랜잭션 하나로 "needle 위치 + 볼륨 크기"를 함께 커밋해 꼬리 자르기 복구가 단순하다(11절).

### 14.5 바꿔야 할 신호

- 노드당 blob 이 수억 개로 늘어 색인이 메모리를 넘는다 → LSM(예: Pebble) 검토.
- 작은 쓰기가 꾸준히 몰려 노드가 초당 ~600 건 근처에 붙는다 → 먼저 **그룹 커밋**, 그래도 부족하면 LSM.
- 검증 실험(보류, 후보 A): SQLite / SQLite + 그룹 커밋 / LSM(Pebble) 을 blob 10만·100만 개로 — 쓰기 처리량, 점 조회 p99,
  압축 중 위치 갱신 비용. 예상: 그룹 커밋 SQLite 가 쓰기에서 LSM 과 비슷하고 읽기·운영은 SQLite 가 낫다.

### 14.6 교재 ↔ 구현

| 교재 | 구현 |
|---|---|
| 큰 파일에 작은 객체 모으기(「여러 작은 객체를 큰 파일 하나에」) | 볼륨 파일 + needle (`datanode/internal/store/needle.go`, `store.go` `put`) |
| object_mapping(표 3, 「객체 찾기」) | 노드 로컬 SQLite `blobs` 표 (`store.go` `openDB`, `commitPut`) |
| 토론거리 3 — SQLite(B+ 트리)가 맞나 | 이 절(14.3~14.5) |
