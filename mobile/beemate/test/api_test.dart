import 'dart:convert';
import 'dart:io';

import 'package:beemate/api.dart';
import 'package:beemate/session.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';

/// 작은 가짜 mini-drive. access 토큰이 `good-N` 이어야 통과, refresh 는 `r-N` → `good-(N+1)`·`r-(N+1)`.
/// 같은 refresh 토큰을 두 번 쓰면 서버처럼 401(재사용 감지).
class FakeDrive {
  late HttpServer server;
  int generation = 0;
  final usedRefresh = <String>{};
  int refreshCalls = 0;
  final uploads = <Map<String, String>>[];

  String get base => 'http://127.0.0.1:${server.port}';

  Future<void> start() async {
    server = await HttpServer.bind('127.0.0.1', 0);
    server.listen(_handle);
  }

  Future<void> _handle(HttpRequest req) async {
    final path = req.uri.path;
    final body = await utf8.decoder.bind(req).join();
    void json(int status, Object data) {
      req.response.statusCode = status;
      req.response.headers.contentType = ContentType.json;
      req.response.write(jsonEncode(data));
      req.response.close();
    }

    if (path == '/api/auth/login') {
      final b = jsonDecode(body) as Map;
      if (b['password'] != 'pw') return json(401, {'detail': '이메일 또는 비밀번호가 올바르지 않습니다.'});
      return json(200, {'access_token': 'good-$generation', 'refresh_token': 'r-$generation', 'expires_in': 900});
    }
    if (path == '/api/auth/refresh') {
      refreshCalls++;
      final token = (jsonDecode(body) as Map)['refresh_token'] as String;
      await Future<void>.delayed(const Duration(milliseconds: 50));
      if (!usedRefresh.add(token) || token != 'r-$generation') return json(401, {'detail': 'refresh 재사용'});
      generation++;
      return json(200, {'access_token': 'good-$generation', 'refresh_token': 'r-$generation', 'expires_in': 900});
    }
    if (req.headers.value('authorization') != 'Bearer good-$generation') {
      return json(401, {'detail': '인증이 필요합니다.'});
    }
    if (path == '/api/beemate/devices' && req.method == 'POST') {
      return json(200, {'id': 7, 'name': '폰', 'platform': 'android', 'is_favorite': false, 'online': false});
    }
    if (path == '/api/beemate/devices') {
      return json(200, [
        {'id': 7, 'name': '폰', 'platform': 'android', 'is_favorite': false, 'online': false},
        {'id': 3, 'name': 'PC', 'platform': 'web', 'is_favorite': true, 'online': true},
      ]);
    }
    if (path == '/api/beemate/transfers') {
      uploads.add({'len': '${body.length}', 'has_from': '${body.contains('name="from_device_id"')}'});
      if (body.length > 5000) return json(413, {'detail': '파일이 너무 큽니다(500 MiB 까지).'});
      return json(201, {'id': 1});
    }
    json(404, {'detail': 'Not Found'});
  }
}

void main() {
  late FakeDrive drive;
  late Session session;
  late Api api;

  setUp(() async {
    FlutterSecureStorage.setMockInitialValues({});
    drive = FakeDrive();
    await drive.start();
    session = Session();
    await session.load();
    api = Api(session);
  });

  tearDown(() => drive.server.close(force: true));

  test('서버 주소 정리', () {
    expect(Session.normalizeServer(' rnd.dacon.kr/drive/ '), 'https://rnd.dacon.kr/drive');
    expect(Session.normalizeServer('http://localhost:7400//'), 'http://localhost:7400');
  });

  test('clientId 는 설치마다 한 번 만들고 다시 읽어도 같다', () async {
    final again = Session();
    await again.load();
    expect(again.clientId, session.clientId);
    expect(session.clientId, isNotEmpty);
  });

  test('로그인 실패는 서버 문구를 그대로', () async {
    await expectLater(
      api.login(drive.base, 'a@b.c', 'nope'),
      throwsA(isA<ApiException>().having((e) => e.message, 'message', '이메일 또는 비밀번호가 올바르지 않습니다.')),
    );
    expect(session.signedIn, isFalse);
  });

  test('로그인 → 기기 등록 → 보낼 곳에서 자기 자신은 빠진다', () async {
    await api.login(drive.base, 'a@b.c', 'pw');
    expect(session.signedIn, isTrue);
    final me = await api.registerDevice('폰');
    expect(session.deviceId, me.id);
    final targets = await api.targets();
    expect(targets.map((d) => d.name), ['PC']);
  });

  test('access 가 만료되면 refresh 한 번으로 동시 요청이 모두 이어진다', () async {
    await api.login(drive.base, 'a@b.c', 'pw');
    session.accessToken = 'expired'; // access 만료를 흉내
    final results = await Future.wait([api.targets(), api.targets(), api.targets()]);
    expect(results.every((r) => r.length == 2), isTrue);
    expect(drive.refreshCalls, 1, reason: '동시에 refresh 를 여러 번 보내면 서버가 재사용으로 보고 세션을 폐기한다');
  });

  test('refresh 가 거절되면 로그아웃된다', () async {
    await api.login(drive.base, 'a@b.c', 'pw');
    session.accessToken = 'expired';
    session.refreshToken = 'stolen';
    await expectLater(api.targets(), throwsA(isA<SignedOutException>()));
    expect(session.signedIn, isFalse);
  });

  test('보내기 — 401 뒤 새 본문으로 다시 보내고, 413 은 서버 문구', () async {
    final dir = await Directory.systemTemp.createTemp('beemate');
    final small = File('${dir.path}/a.txt')..writeAsStringSync('hello');
    final big = File('${dir.path}/b.bin')..writeAsBytesSync(List.filled(8000, 1));
    await api.login(drive.base, 'a@b.c', 'pw');
    await api.registerDevice('폰');
    session.accessToken = 'expired';
    await api.sendFile(path: small.path, filename: 'a.txt', mimeType: 'text/plain', toDeviceId: 3);
    expect(drive.refreshCalls, 1);
    expect(drive.uploads.length, 1, reason: '첫 시도는 401(인증 단계에서 거절), 갱신 뒤 새 본문으로 다시 보내 성공');
    expect(drive.uploads.last['has_from'], 'true');
    await expectLater(
      api.sendFile(path: big.path, filename: 'b.bin', mimeType: null, toDeviceId: 3),
      throwsA(isA<ApiException>().having((e) => e.message, 'message', contains('500 MiB'))),
    );
    await dir.delete(recursive: true);
  });

  test('서버에 닿지 못하면 알아들을 수 있는 문구', () async {
    await expectLater(
      api.login('http://127.0.0.1:1', 'a@b.c', 'pw'),
      throwsA(isA<ApiException>().having((e) => e.message, 'message', contains('연결하지 못했습니다'))),
    );
  });
}
