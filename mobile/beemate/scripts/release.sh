#!/usr/bin/env bash
# BeeMate 릴리스 APK 를 만들어 리포 루트 downloads/beemate.apk 로 둔다(게이트웨이 /downloads/beemate.apk).
#
#   mobile/beemate/scripts/release.sh            # 로컬 downloads/ 에만
#   mobile/beemate/scripts/release.sh --deploy   # + 개발 서버 deploy 의 downloads/ 로 복사
#
# 서명 키: android/key.properties (저장소 밖 키스토어를 가리킨다, README). 없으면 디버그 키로 서명되어
# 이미 깐 앱 위에 덮어 설치가 안 된다 — 그래서 없으면 멈춘다.
set -euo pipefail
APP="$(cd "$(dirname "$0")/.." && pwd)"
ROOT="$(cd "$APP/../.." && pwd)"
FLUTTER="${FLUTTER:-$HOME/tools/flutter/bin/flutter}"
SERVER="${BEEMATE_DEPLOY_SSH:-drive-deployer@112.217.190.130}"
PORT="${BEEMATE_DEPLOY_PORT:-2229}"
DEST="${BEEMATE_DEPLOY_DIR:-/var/local/flex-drive/downloads}"

[ -f "$APP/android/key.properties" ] || { echo "android/key.properties 가 없다 — README 의 서명 키 절을 볼 것"; exit 1; }
cd "$APP"
"$FLUTTER" build apk --release --split-per-abi < /dev/null
# 요즘 폰은 모두 arm64 — 그것만 내준다(전체 묶음 53 MB 대신 18 MB)
mkdir -p "$ROOT/downloads"
cp build/app/outputs/flutter-apk/app-arm64-v8a-release.apk "$ROOT/downloads/beemate.apk"
VERSION=$(grep '^version:' pubspec.yaml | awk '{print $2}')
echo "downloads/beemate.apk ← $VERSION ($(du -h "$ROOT/downloads/beemate.apk" | cut -f1))"

if [ "${1:-}" = "--deploy" ]; then
  scp -P "$PORT" "$ROOT/downloads/beemate.apk" "$SERVER:$DEST/beemate.apk.tmp"
  ssh -p "$PORT" "$SERVER" "mv $DEST/beemate.apk.tmp $DEST/beemate.apk && ls -la $DEST/beemate.apk"
fi
