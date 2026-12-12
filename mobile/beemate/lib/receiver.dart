import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:dio/dio.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';
import 'package:path/path.dart' as p;

import 'api.dart';
import 'models.dart';

/// 받은 파일을 공용 저장소에 넣고 그 위치(content:// uri)를 돌려준다. 실제로는 MainActivity 의 `beemate/media` 채널.
typedef MediaSaver = Future<String> Function(String path, String name, String mime);

const _media = MethodChannel('beemate/media');

Future<String> saveToMediaStore(String path, String name, String mime) async =>
    (await _media.invokeMethod<String>('save', {'path': path, 'name': name, 'mime': mime}))!;

Future<bool> openReceived(String uri, String mime) async =>
    await _media.invokeMethod<bool>('open', {'uri': uri, 'mime': mime}) ?? false;

class Received {
  Received({required this.name, required this.mimeType, required this.size, required this.uri, required this.from, DateTime? at})
      : at = at ?? DateTime.now();

  final String name;
  final String mimeType;
  final int size;
  final String uri;
  final String? from;
  final DateTime at;
  bool get isMedia => mimeType.startsWith('image/') || mimeType.startsWith('video/');

  Map<String, dynamic> toJson() =>
      {'name': name, 'mime': mimeType, 'size': size, 'uri': uri, 'from': from, 'at': at.toIso8601String()};

  static Received fromJson(Map<String, dynamic> j) => Received(
        name: j['name'] as String,
        mimeType: j['mime'] as String,
        size: j['size'] as int,
        uri: j['uri'] as String,
        from: j['from'] as String?,
        at: DateTime.tryParse(j['at'] as String? ?? ''),
      );
}

/// 이 폰이 받는 쪽(spec/beemate.md 「실시간 — 기기별 채널」 그대로).
///
/// 앱이 앞에 있는 동안 이벤트 스트림을 열어 둔다 → 이 폰이 다른 기기의 "보낼 곳" 에 켜짐으로 보인다.
/// `hello` 를 받은 뒤 밀린 목록을 당기고, `pending` 이 올 때마다 다시 당긴다(신호에는 내용이 없다 — 놓쳐도 다음
/// 신호·재접속 때 빠짐없이 받는다). 내려받아 저장하고 나서야 받음 확인(삭제)을 보낸다. 같은 전송이 두 번 당겨질 수
/// 있어 id 로 거른다. 끊기면 1초 → 30초 지수 백오프로 다시 붙는다. 뒤로 가면 끊는다(밀린 것은 서버가 24시간 둔다).
class Receiver extends ChangeNotifier {
  Receiver(this.api, {MediaSaver? saver, Future<Directory> Function()? tempDir, this.historyFile})
      : _save = saver ?? saveToMediaStore,
        _tempDir = tempDir ?? (() async => Directory.systemTemp);

  final Api api;
  final MediaSaver _save;
  final Future<Directory> Function() _tempDir;

  /// 받은 항목 기록(최근 [_historyMax]개, JSON). 앱을 닫았다 열어도 목록이 남게. null 이면 메모리만.
  final Future<File> Function()? historyFile;
  static const _historyMax = 100;
  bool _historyLoaded = false;

  Future<void> loadHistory() async {
    if (_historyLoaded || historyFile == null) return;
    _historyLoaded = true;
    try {
      final f = await historyFile!();
      if (!f.existsSync()) return;
      final list = jsonDecode(await f.readAsString()) as List;
      received.addAll(list.map((e) => Received.fromJson(e as Map<String, dynamic>)));
      notifyListeners();
    } catch (_) {}
  }

  Future<void> _saveHistory() async {
    if (historyFile == null) return;
    try {
      final f = await historyFile!();
      await f.writeAsString(jsonEncode([for (final r in received.take(_historyMax)) r.toJson()]));
    } catch (_) {}
  }

  /// 기기 이름(처음 붙을 때만 쓰인다 — 서버는 이름을 덮어쓰지 않는다).
  String deviceName = 'Android 폰';

  /// 다른 기기 id → 이름(받은 항목에 "어디서" 를 보여 주려고). 보낼 곳 목록에서 채운다.
  Map<int, String> deviceNames = {};

  final List<Received> received = [];
  int unseen = 0;
  bool connected = false;
  String? receiving; // 지금 받는 파일 이름
  int receivingDone = 0, receivingTotal = 0;

  /// 서버가 "내 기기 목록·접속 여부가 바뀌었다"(devices 신호)고 알릴 때 — 보낼 곳 목록을 다시 읽는다.
  VoidCallback? onDevicesChanged;

  /// 하나 받을 때마다(스낵바·그리드 새로 고침).
  final _arrivals = StreamController<Received>.broadcast();
  Stream<Received> get arrivals => _arrivals.stream;

  bool _running = false;
  CancelToken? _cancel;
  bool _pulling = false, _pullAgain = false;
  final Set<int> _done = {};

  void start() {
    if (_running) return;
    _running = true;
    loadHistory();
    _loop();
  }

  void stop() {
    _running = false;
    _cancel?.cancel();
    _cancel = null;
    if (connected) {
      connected = false;
      notifyListeners();
    }
  }

  void markSeen() {
    if (unseen == 0) return;
    unseen = 0;
    notifyListeners();
  }

  Future<void> _loop() async {
    var backoff = const Duration(seconds: 1);
    while (_running) {
      final cancel = CancelToken();
      _cancel = cancel;
      try {
        await for (final event in api.events(name: deviceName, cancel: cancel)) {
          if (event['type'] == 'hello') {
            connected = true;
            backoff = const Duration(seconds: 1);
            notifyListeners();
            unawaited(pull());
          } else if (event['type'] == 'pending') {
            unawaited(pull());
          } else if (event['type'] == 'devices') {
            onDevicesChanged?.call();
          }
        }
      } on SignedOutException {
        _running = false;
      } catch (_) {
        // 끊김·네트워크 — 아래에서 기다렸다 다시
      }
      if (connected) {
        connected = false;
        notifyListeners();
      }
      if (!_running) break;
      await Future<void>.delayed(backoff);
      backoff = Duration(seconds: (backoff.inSeconds * 2).clamp(1, 30));
    }
  }

  /// 밀린 전송을 모두 받는다. 도는 중에 다시 불리면 끝난 뒤 한 번 더 돈다.
  Future<void> pull() async {
    if (_pulling) {
      _pullAgain = true;
      return;
    }
    _pulling = true;
    try {
      do {
        _pullAgain = false;
        final pending = await api.pendingTransfers();
        for (final t in pending) {
          if (_done.contains(t.id)) continue;
          await _receive(t);
        }
      } while (_pullAgain && _running);
    } catch (_) {
      // 다음 신호·재접속 때 다시
    } finally {
      _pulling = false;
      receiving = null;
      notifyListeners();
    }
  }

  Future<void> _receive(Transfer t) async {
    receiving = t.name;
    receivingDone = 0;
    receivingTotal = t.size;
    notifyListeners();
    final dir = await _tempDir();
    final tmp = p.join(dir.path, 'beemate-in-${t.id}');
    try {
      await api.downloadTransfer(t.id, tmp, onProgress: (done, _) {
        receivingDone = done;
        notifyListeners();
      });
      final uri = await _save(tmp, _safeName(t.name), t.mimeType);
      _done.add(t.id);
      await api.ackTransfer(t.id);
      final item = Received(
        name: t.name,
        mimeType: t.mimeType,
        size: t.size,
        uri: uri,
        from: t.fromDeviceId == null ? null : deviceNames[t.fromDeviceId],
      );
      received.insert(0, item);
      if (received.length > _historyMax) received.removeRange(_historyMax, received.length);
      unseen++;
      unawaited(_saveHistory());
      _arrivals.add(item);
    } finally {
      try {
        File(tmp).deleteSync();
      } catch (_) {}
    }
  }

  /// 경로 구분자 등 저장소가 받지 않는 글자를 바꾼다.
  static String _safeName(String name) {
    final cleaned = name.replaceAll(RegExp(r'[\\/:*?"<>|\x00-\x1f]'), '_').trim();
    return cleaned.isEmpty ? 'beemate-file' : cleaned;
  }

  @override
  void dispose() {
    stop();
    _arrivals.close();
    super.dispose();
  }
}
