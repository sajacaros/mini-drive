import 'dart:async';
import 'dart:io';

import 'package:device_info_plus/device_info_plus.dart';
import 'package:flutter/widgets.dart';
import 'package:path_provider/path_provider.dart';

import 'api.dart';
import 'models.dart';
import 'receiver.dart';
import 'session.dart';
import 'uploads.dart';

/// 보낼 곳 목록. 앱이 앞에 있는 동안 15초마다 다시 불러 켜짐 표시를 맞춘다(서버의 켜짐 TTL 75초).
class Targets extends ChangeNotifier {
  Targets(this.api, {this.onDevices});

  final Api api;
  final void Function(List<Device>)? onDevices;
  List<Device> devices = [];
  bool loading = false;
  String? error;
  Timer? _timer;

  bool _again = false;

  Future<void> refresh() async {
    if (!api.session.signedIn) return;
    if (loading) {
      _again = true; // 읽는 중에 온 신호 — 끝나고 한 번 더
      return;
    }
    loading = true;
    notifyListeners();
    try {
      final list = await api.targets();
      // 접속 중이 먼저(서버 정렬은 ★ 먼저). 같은 무리 안에서는 서버 순서를 지킨다.
      devices = [...list.where((d) => d.online), ...list.where((d) => !d.online)];
      onDevices?.call(devices);
      error = null;
    } catch (e) {
      error = e is ApiException ? e.message : '$e';
    } finally {
      loading = false;
      notifyListeners();
    }
    if (_again) {
      _again = false;
      await refresh();
    }
  }

  void start() {
    _timer?.cancel();
    refresh();
    _timer = Timer.periodic(const Duration(seconds: 30), (_) => refresh());
  }

  void stop() {
    _timer?.cancel();
    _timer = null;
  }

  @override
  void dispose() {
    stop();
    super.dispose();
  }
}

class AppState {
  AppState() {
    api = Api(session);
    uploads = Uploads(api);
    receiver = Receiver(
      api,
      tempDir: getTemporaryDirectory,
      historyFile: () async => File('${(await getApplicationSupportDirectory()).path}/received.json'),
    );
    targets = Targets(api, onDevices: (ds) => receiver.deviceNames.addAll({for (final d in ds) d.id: d.name}));
    // 기기 목록은 받기 스트림의 devices 신호로 실시간 갱신한다(주기 갱신은 안전망)
    receiver.onDevicesChanged = targets.refresh;
  }

  final Session session = Session();
  late final Api api;
  late final Uploads uploads;
  late final Targets targets;
  late final Receiver receiver;

  /// 로그인 전에 공유 메뉴로 받은 파일 — 로그인하면 공유 화면으로 넘긴다.
  final ValueNotifier<List<OutgoingFile>?> pendingShare = ValueNotifier(null);

  /// 로그인 직후·앱 시작 때 이 폰을 기기로 등록(upsert)한다. 기본 이름은 "POCO X6 Pro" 처럼 기기 이름.
  Future<void> registerThisDevice() async {
    String name = 'Android 폰';
    try {
      final info = await DeviceInfoPlugin().androidInfo;
      final candidates = [info.name, '${info.brand} ${info.model}'];
      name = candidates.firstWhere((s) => s.trim().isNotEmpty, orElse: () => name).trim();
    } catch (_) {}
    receiver.deviceName = name;
    await api.registerDevice(name);
  }
}

class AppScope extends InheritedWidget {
  const AppScope({super.key, required this.state, required super.child});

  final AppState state;

  static AppState of(BuildContext context) => context.dependOnInheritedWidgetOfExactType<AppScope>()!.state;

  @override
  bool updateShouldNotify(AppScope oldWidget) => state != oldWidget.state;
}
