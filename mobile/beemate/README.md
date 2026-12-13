# BeeMate — 안드로이드 앱

폰에서 내 PC·다른 폰으로 사진·파일을 바로 보내고, 앱이 켜져 있으면 받기도 하는 앱. 설계는 `spec/beemate.md`(「폰 앱 — 3단계」), 받는 쪽은 드라이브 웹의
`/beemate` 탭이다.

## 쓰는 법

1. 폰 브라우저로 드라이브의 BeeMate 페이지(`https://rnd.dacon.kr/drive/beemate`)를 열고 **Android 앱 받기**.
   또는 바로 `https://rnd.dacon.kr/drive/downloads/beemate.apk`.
2. 처음이면 "출처를 알 수 없는 앱 설치"를 그 브라우저에 허용 → 설치. HyperOS(샤오미·포코)는 보안 검사 경고가 떠도 설치.
3. 드라이브 계정으로 로그인. 이 폰이 기기로 등록된다(이름·★·숨김은 PC 의 BeeMate 탭 기기 관리에서).
4. PC 에서 드라이브에 로그인해 둔다(어느 화면이든) → 앱 오른쪽 벽에 그 PC 가 나온다.
5. 보내기
   - **둘러보기**: 탐색기처럼 앨범(최근 항목·카메라·스크린샷·다운로드·BeeMate…)을 열어 본다. 위쪽 경로의 "앨범"이나
     뒤로 가기로 앨범 목록. 앱바 버튼으로 그리드 ↔ 이름 목록(이름·날짜·크기/길이), 고른 보기는 기억한다.
   - **끌기**: 사진·동영상을 길게 눌러 오른쪽 벽 아무 데나 놓는다 → 보낼 곳을 고른다. 여러 개 고른 뒤 끌면 고른 것 전부
     (앨범을 오가며 고를 수 있다).
   - **고르고 보내기**: 눌러서 여러 개 고르고 벽의 기기를 누르거나 왼쪽 아래 "N개 보내기".
   - **공유 메뉴**: 다른 앱(갤러리·파일·카톡…)에서 공유 → BeeMate → 기기. 사진이 아닌 파일도 된다.
   - **찍어서 보내기**: 왼쪽 아래 버튼 → 찍고 → 보낼 곳 고르기. 찍은 사진은 갤러리 BeeMate 앨범에도 남는다.
   - 보낼 곳에는 **지금 접속 중인 기기**(앱을 켠 폰, 드라이브에 로그인한 브라우저)가 먼저 나오고, 꺼져 있는 ★ 기기는 흐리게
     뒤에 나온다(켜지면 받는다). 접속·끊김은 서버가 바로 알려 준다.
   - 보낸 파일은 **드라이브의 BeeMate 폴더**에 30일 동안 남는다(저장 용량에 포함).

6. 받기: 앱이 켜져 있으면 제목 아래 "받기 켜짐" — 다른 기기의 보낼 곳에 이 폰이 나온다. 받은 사진·동영상은 갤러리
   `BeeMate` 앨범(Pictures·Movies/BeeMate), 그 밖은 `Download/BeeMate`. 위의 받은 항목 아이콘에서 다시 열 수 있다.
   앱이 꺼져 있는 동안 온 것은 서버가 24시간 두었다가 다음에 켤 때 받는다.

업데이트는 새 APK 를 받아 덮어 설치한다(로그인 유지).

## 구조

| 파일 | |
|---|---|
| `lib/session.dart` | 서버 주소·토큰·`client_id`(설치마다 한 번) — `flutter_secure_storage` |
| `lib/api.dart` | `/api/auth/*`, `/api/beemate/*`. 401 이면 refresh 한 번만(동시 요청도 하나로 — 서버는 refresh 재사용을 탈취로 보고 세션을 모두 폐기) |
| `lib/uploads.dart` | 보내기 줄(동시 2개, 진행률, 다시 보내기·취소) |
| `lib/app_state.dart` | 보낼 곳 목록(15초마다 — 서버 켜짐 TTL 75초), 기기 등록 |
| `lib/screens/home_screen.dart` | 앨범 탐색(목록 → 앨범 안, 그리드·이름 목록) + 오른쪽 벽(벽 전체가 `DragTarget` 하나, 놓으면 `pickTarget`) |
| `lib/receiver.dart` | 받기 — 이벤트 스트림·밀린 목록 당기기·내려받아 저장·받음 확인·받은 항목 기록 |
| `lib/screens/share_screen.dart`, `received_screen.dart` | 공유 메뉴로 들어온 파일 / 받은 항목 |
| `android/.../MainActivity.kt` | 채널 `beemate/media`: 공유 파일을 캐시로 복사(`takeShared`), 받은 파일을 MediaStore 에 저장(`save`)·열기(`open`) |

## 개발

```bash
cd mobile/beemate
~/tools/flutter/bin/flutter test            # API·세션 단위 테스트(가짜 서버)
~/tools/flutter/bin/flutter build apk --debug
```

디버그 빌드만 평문 HTTP 를 허용한다(`android/app/src/debug/AndroidManifest.xml`) — 에뮬레이터에서 로컬 격리
스택에 붙을 때 로그인 화면의 서버 주소를 `http://10.0.2.2:7410` 으로. 릴리스는 https 만.

두 대로 주고받기 시연: AVD 두 개(`-port 5554`, `-port 5556`)에 디버그 APK 를 깔고 같은 계정으로 로그인, 기기 이름은
PC 기기 관리(또는 `PATCH /api/beemate/devices/{id}`)로 구분. `adb -s <기기> shell input motionevent DOWN/MOVE/UP` 으로 끌기.

## 서명 키와 배포

릴리스 서명 키는 저장소 밖 `~/.android/beemate-release.jks`, 비밀번호는 `android/key.properties`(gitignore):

```
storePassword=…
keyPassword=…
keyAlias=beemate
storeFile=/home/…/.android/beemate-release.jks
```

**이 키를 잃으면 폰에서 덮어 설치가 안 된다**(앱을 지우고 다시 깔아야 함). 키스토어와 key.properties 를 함께 백업할 것.

```bash
mobile/beemate/scripts/release.sh            # → downloads/beemate.apk (arm64)
mobile/beemate/scripts/release.sh --deploy   # + 개발 서버 /var/local/flex-drive/downloads/
```

게이트웨이 nginx 가 리포 루트 `downloads/` 를 `/downloads/` 로 내준다(`nginx/conf.d/default.conf`). 버전을 올릴 때는
`pubspec.yaml` 의 `version: x.y.z+N` 에서 `N`(versionCode)을 꼭 올린다 — 같거나 낮으면 덮어 설치가 거절된다.
