#!/usr/bin/env bash
# Mini Drive 게이트웨이 경로 스모크 검증 — nginx 가 presigned URL 로 스토리지를 부르는 /_s3/ 경로.
# 통합 테스트(ASGI)는 이 경로를 타지 않으므로 스토리지를 바꾸면 이걸로 확인한다.
#
#   objstore/scripts/gateway-smoke.sh http://localhost:7400
#
# 빈 DB 면 셋업 위저드로 테스트 admin 을 만든다. 파일을 올리므로 운영 스택에서 돌리지 않는다.
set -u
B=${1:-http://localhost:7400}
D=$(mktemp -d)
trap 'rm -rf "$D"' EXIT
pass=0; fail=0
ok()  { echo "  PASS $1"; pass=$((pass+1)); }
bad() { echo "  FAIL $1"; fail=$((fail+1)); }
check() { if [ "$2" = "$3" ]; then ok "$1"; else bad "$1 (expected $3, got $2)"; fi; }

json() { python3 -I -c "import json,sys; print(json.load(sys.stdin)$1)"; }

# 스택이 막 떴으면 backend 가 준비될 때까지 기다린다(최대 90초)
for _ in $(seq 1 45); do
  [ "$(curl -s -o /dev/null -w '%{http_code}' $B/health)" = 200 ] && break
  sleep 2
done
[ "$(curl -s -o /dev/null -w '%{http_code}' $B/health)" = 200 ] || { echo "게이트웨이 /health 가 200 이 아니다"; exit 1; }

# 셋업(빈 DB) 또는 기존 admin 로그인
curl -s -o /dev/null -X POST $B/api/setup -H 'Content-Type: application/json' \
  -d '{"admin_email":"admin@example.com","admin_password":"Adm1n!pass"}'
TOKEN=$(curl -s -X POST $B/api/auth/login -H 'Content-Type: application/json' \
  -d '{"email":"admin@example.com","password":"Adm1n!pass"}' | json "['access_token']")
H="Authorization: Bearer $TOKEN"

head -c 3000 /dev/urandom > $D/small.bin
head -c $((25*1024*1024+123)) /dev/urandom > $D/big.mp4     # 10 MiB 초과 → boto3 관리형 멀티파트
up() { curl -s -H "$H" -F "file=@$1" $B/api/files/upload | json "['id']"; }
SUFFIX=$(date +%s)
cp $D/small.bin $D/small-$SUFFIX.bin && cp $D/big.mp4 $D/big-$SUFFIX.mp4
SMALL=$(up $D/small-$SUFFIX.bin); BIG=$(up $D/big-$SUFFIX.mp4)
echo "업로드: small=$SMALL big=$BIG"

# 1. 전체 다운로드 (X-Accel-Redirect → /_s3/ presigned → objstore)
curl -s -H "$H" -o $D/small.out $B/api/files/$SMALL/download
cmp -s $D/small.bin $D/small.out && ok "작은 파일 다운로드 바이트 일치" || bad "작은 파일 다운로드"
curl -s -H "$H" -o $D/big.out $B/api/files/$BIG/download
cmp -s $D/big.mp4 $D/big.out && ok "25 MiB(멀티파트) 다운로드 바이트 일치" || bad "큰 파일 다운로드"

# 2. Range → 206 (동영상 탐색). 멀티파트 경계(10 MiB) 를 넘는 범위
S0=$((10*1024*1024-5)); S1=$((10*1024*1024+4))
code=$(curl -s -H "$H" -H "Range: bytes=$S0-$S1" -o $D/range.out -w '%{http_code}' $B/api/files/$BIG/download)
check "Range 요청 상태" "$code" 206
cmp -s <(tail -c +$((S0+1)) $D/big.mp4 | head -c 10) $D/range.out && ok "파트 경계를 넘는 Range 바이트 일치" || bad "Range 바이트"

# 3. 조건부 재검증 → 304
ETAG=$(curl -s -D - -o /dev/null -H "$H" $B/api/files/$SMALL/download | awk -F': ' 'tolower($1)=="etag"{print $2}' | tr -d '\r')
code=$(curl -s -o /dev/null -w '%{http_code}' -H "$H" -H "If-None-Match: $ETAG" $B/api/files/$SMALL/download)
check "If-None-Match 재검증(ETag=$ETAG)" "$code" 304

# 4. 일회성 다운로드 티켓
URL=$(curl -s -X POST -H "$H" $B/api/files/$SMALL/download-ticket | json "['url']")
curl -s -o $D/ticket.out "$B$URL"
cmp -s $D/small.bin $D/ticket.out && ok "다운로드 티켓 바이트 일치" || bad "다운로드 티켓"

# 5. 공개 공유 링크 다운로드(무인증)
SHARE=$(curl -s -X POST -H "$H" -H 'Content-Type: application/json' -d "{\"file_id\":$SMALL,\"permission\":\"download\"}" $B/api/shares | json "['share_url']")
curl -s -X POST -o $D/share.out $B/api/public/shares/$SHARE/download
cmp -s $D/small.bin $D/share.out && ok "공유 링크 다운로드 바이트 일치" || bad "공유 링크 다운로드"

# 6. 새 버전 → 옛 버전 다운로드(CopyObject 스냅샷) → 복원
head -c 4000 /dev/urandom > $D/small2.bin
code=$(curl -s -o /dev/null -w '%{http_code}' -H "$H" -F "file=@$D/small2.bin;filename=small-$SUFFIX.bin" $B/api/files/$SMALL/upload)
check "새 버전 업로드" "$code" 201
curl -s -H "$H" -o $D/v1.out $B/api/files/$SMALL/versions/1/download
cmp -s $D/small.bin $D/v1.out && ok "버전 1 다운로드 = 옛 내용" || bad "버전 1 다운로드"
curl -s -o /dev/null -X POST -H "$H" $B/api/files/$SMALL/versions/1/restore
curl -s -H "$H" -o $D/restored.out $B/api/files/$SMALL/download
cmp -s $D/small.bin $D/restored.out && ok "버전 1 복원" || bad "버전 1 복원"

# 7. presigned URL 을 직접 노출하지 않는다 — /_s3/ 는 internal
code=$(curl -s -o /dev/null -w '%{http_code}' "$B/_s3/minidrive/anything")
check "/_s3/ 직접 접근 차단" "$code" 404

echo "결과: PASS $pass / FAIL $fail"
[ $fail -eq 0 ]
