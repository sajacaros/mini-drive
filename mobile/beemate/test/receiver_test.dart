import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:beemate/api.dart';
import 'package:beemate/receiver.dart';
import 'package:beemate/session.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';

/// 받는 쪽만 흉내 낸 가짜 서버: 이벤트 스트림(hello → 필요할 때 pending), 밀린 목록, 내려받기, 받음 확인.
class FakeInbox {
  late HttpServer server;
  final pending = <int, (String name, String mime, List<int> bytes)>{};
  final acked = <int>[];
  int listCalls = 0;
  int connects = 0;
  HttpResponse? _stream;

  String get base => 'http://127.0.0.1:${server.port}';

  Future<void> start() async {
    server = await HttpServer.bind('127.0.0.1', 0);
    server.listen(_handle);
  }

  /// 새 전송이 왔다고 알린다.
  void push(int id, String name, String mime, List<int> bytes) {
    pending[id] = (name, mime, bytes);
    _stream?.write('data: ${jsonEncode({'type': 'pending'})}\n\n');
    _stream?.flush();
  }

  /// 기기 목록이 바뀌었다고 알린다.
  void devicesChanged() {
    _stream?.write('data: ${jsonEncode({'type': 'devices'})}\n\n');
    _stream?.flush();
  }

  /// 서버 쪽에서 스트림을 끊는다(재접속 확인용).
  Future<void> dropStream() async {
    final s = _stream;
    _stream = null;
    await s?.close();
  }

  Future<void> _handle(HttpRequest req) async {
    final path = req.uri.path;
    final res = req.response;
    if (req.headers.value('authorization') != 'Bearer good') {
      res.statusCode = 401;
      return res.close();
    }
    if (path == '/api/beemate/events') {
      connects++;
      expect(req.uri.queryParameters['platform'], 'android');
      res.headers.contentType = ContentType('text', 'event-stream');
      res.bufferOutput = false;
      res.write(': connected\n\n');
      res.write('data: ${jsonEncode({'type': 'hello', 'device_id': 7})}\n\n');
      res.write(': ping\n\n');
      await res.flush();
      _stream = res;
      return; // 열어 둔다
    }
    if (path == '/api/beemate/transfers' && req.method == 'GET') {
      listCalls++;
      res.headers.contentType = ContentType.json;
      res.write(jsonEncode([
        for (final e in pending.entries)
          {
            'id': e.key,
            'to_device_id': 7,
            'from_device_id': 3,
            'name': e.value.$1,
            'mime_type': e.value.$2,
            'size': e.value.$3.length,
            'created_at': '2026-12-13T00:00:00Z',
            'expires_at': '2026-12-14T00:00:00Z',
          }
      ]));
      return res.close();
    }
    final content = RegExp(r'^/api/beemate/transfers/(\d+)/content$').firstMatch(path);
    if (content != null) {
      final t = pending[int.parse(content.group(1)!)];
      if (t == null) {
        res.statusCode = 404;
        return res.close();
      }
      res.add(t.$3);
      return res.close();
    }
    final ack = RegExp(r'^/api/beemate/transfers/(\d+)$').firstMatch(path);
    if (ack != null && req.method == 'DELETE') {
      final id = int.parse(ack.group(1)!);
      pending.remove(id);
      acked.add(id);
      res.statusCode = 204;
      return res.close();
    }
    res.statusCode = 404;
    await res.close();
  }
}

Future<void> until(bool Function() cond, {Duration timeout = const Duration(seconds: 5)}) async {
  final end = DateTime.now().add(timeout);
  while (!cond()) {
    if (DateTime.now().isAfter(end)) throw TimeoutException('조건이 끝내 참이 되지 않았다');
    await Future<void>.delayed(const Duration(milliseconds: 20));
  }
}

void main() {
  late FakeInbox inbox;
  late Session session;
  late Receiver receiver;
  late Directory tmp;
  final saved = <String, List<int>>{};

  setUp(() async {
    FlutterSecureStorage.setMockInitialValues({});
    inbox = FakeInbox();
    await inbox.start();
    session = Session();
    await session.load();
    await session.signIn(server: inbox.base, email: 'a@b.c', access: 'good', refresh: 'r');
    await session.saveDeviceId(7);
    tmp = await Directory.systemTemp.createTemp('beemate-recv');
    saved.clear();
    receiver = Receiver(
      Api(session),
      tempDir: () async => tmp,
      saver: (path, name, mime) async {
        saved[name] = File(path).readAsBytesSync();
        return 'content://test/$name';
      },
    )..deviceNames = {3: '내 PC'};
  });

  tearDown(() async {
    receiver.stop();
    await inbox.server.close(force: true);
    await tmp.delete(recursive: true);
  });

  test('붙으면 밀린 것을 받고, pending 신호마다 새것을 받는다 — 저장 뒤에 받음 확인', () async {
    inbox.pending[1] = ('밀린 사진.jpg', 'image/jpeg', [1, 2, 3]);
    final arrivals = <Received>[];
    receiver.arrivals.listen(arrivals.add);
    receiver.start();

    await until(() => arrivals.isNotEmpty);
    expect(inbox.acked, [1]);
    expect(receiver.connected, isTrue);
    expect(saved['밀린 사진.jpg'], [1, 2, 3]);
    expect(arrivals.single.from, '내 PC');

    inbox.push(2, 'report.pdf', 'application/pdf', List.filled(5000, 9));
    await until(() => arrivals.length == 2);
    expect(inbox.acked, [1, 2]);
    expect(saved['report.pdf']!.length, 5000);
    expect(receiver.received.map((r) => r.name), ['report.pdf', '밀린 사진.jpg']);
    expect(receiver.unseen, 2);
    expect(tmp.listSync(), isEmpty, reason: '임시 파일은 지운다');
  });

  test('저장소가 받지 못하는 글자는 바꿔 저장한다', () async {
    inbox.pending[5] = ('a/b:c?.txt', 'text/plain', [65]);
    receiver.start();
    await until(() => inbox.acked.contains(5));
    expect(saved.keys.single, 'a_b_c_.txt');
  });

  test('저장에 실패하면 받음 확인을 보내지 않는다(서버에 남아 다음에 다시)', () async {
    receiver = Receiver(Api(session), tempDir: () async => tmp, saver: (_, _, _) async => throw Exception('디스크 가득'));
    inbox.pending[9] = ('x.jpg', 'image/jpeg', [1]);
    receiver.start();
    await until(() => inbox.listCalls >= 1);
    await Future<void>.delayed(const Duration(milliseconds: 200));
    expect(inbox.acked, isEmpty);
    expect(inbox.pending.containsKey(9), isTrue);
  });

  test('서버가 스트림을 끊으면 다시 붙고, 그사이 온 것도 받는다', () async {
    receiver.start();
    await until(() => receiver.connected);
    await inbox.dropStream();
    inbox.pending[3] = ('끊긴 사이.png', 'image/png', [7]);
    await until(() => inbox.connects >= 2, timeout: const Duration(seconds: 5));
    await until(() => inbox.acked.contains(3));
  });

  test('받은 항목은 파일에 남아 새 Receiver 가 다시 읽는다', () async {
    final history = File('${tmp.path}/received.json');
    receiver = Receiver(Api(session), tempDir: () async => tmp, saver: (_, n, _) async => 'content://t/$n',
        historyFile: () async => history);
    inbox.pending[11] = ('keep.jpg', 'image/jpeg', [1]);
    receiver.start();
    await until(() => history.existsSync() && history.readAsStringSync().contains('keep.jpg'));
    receiver.stop();
    final again = Receiver(Api(session), historyFile: () async => history);
    await again.loadHistory();
    expect(again.received.single.name, 'keep.jpg');
    expect(again.received.single.uri, 'content://t/keep.jpg');
  });

  test('devices 신호가 오면 기기 목록을 다시 읽으라고 알린다', () async {
    var calls = 0;
    receiver.onDevicesChanged = () => calls++;
    receiver.start();
    await until(() => receiver.connected);
    inbox.devicesChanged();
    await until(() => calls == 1);
    expect(inbox.acked, isEmpty, reason: 'devices 는 받을 것이 아니다');
  });

  test('stop 하면 끊긴다', () async {
    receiver.start();
    await until(() => receiver.connected);
    receiver.stop();
    expect(receiver.connected, isFalse);
  });
}
