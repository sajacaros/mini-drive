import 'dart:async';

import 'package:dio/dio.dart';
import 'package:flutter/foundation.dart';

import 'api.dart';
import 'models.dart';

enum UploadState { waiting, sending, done, failed }

class Upload {
  Upload(this.file, this.target);

  final OutgoingFile file;
  final Device target;
  UploadState state = UploadState.waiting;
  int sent = 0;
  String? error;
  final CancelToken cancel = CancelToken();

  double get progress => file.size == 0 ? (state == UploadState.done ? 1 : 0) : sent / file.size;
}

/// 보내기 줄. 한 번에 둘까지 보낸다 — 사진 열 장을 한꺼번에 끌어도 순서대로 차례가 온다.
/// 끝난 항목은 잠시 보였다가 사라지고, 실패한 항목은 사용자가 닫거나 다시 보낼 때까지 남는다.
class Uploads extends ChangeNotifier {
  Uploads(this.api);

  final Api api;
  static const _parallel = 2;

  final List<Upload> items = [];
  int get active => items.where((u) => u.state == UploadState.waiting || u.state == UploadState.sending).length;

  /// 이번에 보낸 묶음 결과를 기다리고 싶은 쪽(공유 화면)을 위해 항목들을 돌려준다.
  List<Upload> enqueue(List<OutgoingFile> files, Device target) {
    final added = [for (final f in files) Upload(f, target)];
    items.addAll(added);
    notifyListeners();
    _pump();
    return added;
  }

  void retry(Upload u) {
    if (u.state != UploadState.failed) return;
    final again = Upload(u.file, u.target);
    items[items.indexOf(u)] = again;
    notifyListeners();
    _pump();
  }

  void dismiss(Upload u) {
    if (u.state == UploadState.sending || u.state == UploadState.waiting) {
      u.cancel.cancel();
    }
    items.remove(u);
    notifyListeners();
    _pump();
  }

  void _pump() {
    var sending = items.where((u) => u.state == UploadState.sending).length;
    for (final u in items) {
      if (sending >= _parallel) break;
      if (u.state == UploadState.waiting) {
        sending++;
        _run(u);
      }
    }
  }

  Future<void> _run(Upload u) async {
    u.state = UploadState.sending;
    notifyListeners();
    var lastNotify = DateTime.now();
    try {
      await api.sendFile(
        path: u.file.path,
        filename: u.file.name,
        mimeType: u.file.mimeType,
        toDeviceId: u.target.id,
        cancel: u.cancel,
        onProgress: (sent, _) {
          u.sent = sent;
          final now = DateTime.now();
          if (now.difference(lastNotify).inMilliseconds > 100) {
            lastNotify = now;
            notifyListeners();
          }
        },
      );
      u.sent = u.file.size;
      u.state = UploadState.done;
      Timer(const Duration(seconds: 4), () {
        if (items.remove(u)) notifyListeners();
      });
    } on DioException catch (e) {
      if (e.type == DioExceptionType.cancel) return;
      u.state = UploadState.failed;
      u.error = '보내지 못했습니다.';
    } catch (e) {
      u.state = UploadState.failed;
      u.error = e is ApiException ? e.message : '보내지 못했습니다: $e';
    }
    notifyListeners();
    _pump();
  }
}
