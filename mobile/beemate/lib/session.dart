import 'package:flutter/foundation.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:uuid/uuid.dart';

/// 로그인 상태와 이 설치의 고유 값. 토큰은 안드로이드 Keystore 로 암호화된 저장소에 둔다.
///
/// - `clientId` 는 앱 설치마다 한 번 만든다. 서버는 (user, client_id) 로 기기를 찾거나 만든다(spec/beemate.md
///   「기기 — 자동 등록」). 그래서 로그아웃해도 지우지 않는다 — 다시 로그인하면 같은 기기다.
/// - refresh 토큰은 7일 회전이라 7일 넘게 안 쓰면 다시 로그인한다.
class Session extends ChangeNotifier {
  Session({FlutterSecureStorage? storage}) : _storage = storage ?? const FlutterSecureStorage();

  static const defaultServer = 'https://rnd.dacon.kr/drive';

  final FlutterSecureStorage _storage;

  String server = defaultServer;
  String? email;
  String? accessToken;
  String? refreshToken;
  late String clientId;
  int? deviceId;
  bool loaded = false;
  /// 보기 방식 — 그리드(기본) 또는 이름 목록. 이 설치에만 남는다.
  bool listView = false;

  bool get signedIn => refreshToken != null;
  String get apiBase => '$server/api';

  Future<void> load() async {
    final all = await _storage.readAll();
    server = all['server'] ?? defaultServer;
    email = all['email'];
    accessToken = all['access'];
    refreshToken = all['refresh'];
    deviceId = int.tryParse(all['device_id'] ?? '');
    listView = all['view'] == 'list';
    clientId = all['client_id'] ?? '';
    if (clientId.isEmpty) {
      clientId = const Uuid().v4();
      await _storage.write(key: 'client_id', value: clientId);
    }
    loaded = true;
    notifyListeners();
  }

  /// 서버 주소를 정리한다: 앞뒤 공백·끝 슬래시를 빼고, 스킴이 없으면 https.
  static String normalizeServer(String raw) {
    var s = raw.trim();
    while (s.endsWith('/')) {
      s = s.substring(0, s.length - 1);
    }
    if (s.isNotEmpty && !s.startsWith('http://') && !s.startsWith('https://')) {
      s = 'https://$s';
    }
    return s;
  }

  Future<void> signIn({
    required String server,
    required String email,
    required String access,
    required String refresh,
  }) async {
    this.server = server;
    this.email = email;
    accessToken = access;
    refreshToken = refresh;
    await _storage.write(key: 'server', value: server);
    await _storage.write(key: 'email', value: email);
    await saveTokens(access, refresh, notify: false);
    notifyListeners();
  }

  Future<void> saveTokens(String access, String refresh, {bool notify = true}) async {
    accessToken = access;
    refreshToken = refresh;
    await _storage.write(key: 'access', value: access);
    await _storage.write(key: 'refresh', value: refresh);
    if (notify) notifyListeners();
  }

  Future<void> saveDeviceId(int id) async {
    deviceId = id;
    await _storage.write(key: 'device_id', value: '$id');
  }

  Future<void> saveListView(bool list) async {
    listView = list;
    await _storage.write(key: 'view', value: list ? 'list' : 'grid');
  }

  /// 토큰만 지운다. 서버 주소·이메일·clientId 는 남겨 다음 로그인을 편하게 한다.
  Future<void> signOut() async {
    accessToken = null;
    refreshToken = null;
    deviceId = null;
    await _storage.delete(key: 'access');
    await _storage.delete(key: 'refresh');
    await _storage.delete(key: 'device_id');
    notifyListeners();
  }
}
