import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:dio/dio.dart';

import 'models.dart';
import 'session.dart';

/// 서버가 거절한 요청. message 는 사용자에게 그대로 보여 줄 문장이다.
class ApiException implements Exception {
  ApiException(this.message, {this.status});

  final String message;
  final int? status;

  @override
  String toString() => message;
}

/// 다시 로그인해야 한다(refresh 토큰 만료·폐기).
class SignedOutException extends ApiException {
  SignedOutException() : super('다시 로그인해 주세요.', status: 401);
}

/// mini-drive API (`/api/auth`, `/api/beemate`).
///
/// 401 이면 refresh 로 토큰을 바꾼 뒤 **한 번만** 다시 보낸다. refresh 는 한 번에 하나만 돈다 — 서버는 같은
/// refresh 토큰이 두 번 쓰이면 재사용으로 보고 그 사용자의 세션을 모두 폐기한다.
class Api {
  Api(this.session)
      : _dio = Dio(BaseOptions(
          connectTimeout: const Duration(seconds: 10),
          receiveTimeout: const Duration(seconds: 60),
          // 큰 동영상도 보내므로 전송 시간 제한은 두지 않는다
          validateStatus: (_) => true,
        ));

  final Session session;
  final Dio _dio;
  Completer<void>? _refreshing;

  // --- 인증 ----------------------------------------------------------------

  Future<void> login(String server, String email, String password) async {
    final res = await _send(() => _dio.post(
          '$server/api/auth/login',
          data: {'email': email, 'password': password},
        ));
    if (res.statusCode != 200) throw _error(res, fallback: '로그인하지 못했습니다.');
    final body = res.data as Map<String, dynamic>;
    await session.signIn(
      server: server,
      email: email,
      access: body['access_token'] as String,
      refresh: body['refresh_token'] as String,
    );
  }

  Future<void> logout() async {
    final refresh = session.refreshToken;
    if (refresh != null) {
      // 서버에서 refresh 를 폐기한다. 실패해도(오프라인 등) 이 기기에서는 지운다.
      try {
        await _authed((h) => _dio.post('${session.apiBase}/auth/logout',
            data: {'refresh_token': refresh}, options: Options(headers: h)));
      } catch (_) {}
    }
    await session.signOut();
  }

  Future<void> _refresh() async {
    final running = _refreshing;
    if (running != null) return running.future;
    final done = Completer<void>();
    // 기다리는 다른 요청이 없을 때 실패가 "처리 안 된 비동기 오류"로 새지 않게(이 호출은 rethrow 로 받는다)
    done.future.ignore();
    _refreshing = done;
    try {
      final token = session.refreshToken;
      if (token == null) throw SignedOutException();
      final res = await _send(() => _dio.post('${session.apiBase}/auth/refresh', data: {'refresh_token': token}));
      if (res.statusCode == 401 || res.statusCode == 403) {
        await session.signOut();
        throw SignedOutException();
      }
      if (res.statusCode != 200) throw _error(res, fallback: '인증을 갱신하지 못했습니다.');
      final body = res.data as Map<String, dynamic>;
      await session.saveTokens(body['access_token'] as String, body['refresh_token'] as String);
      done.complete();
    } catch (e) {
      done.completeError(e);
      rethrow;
    } finally {
      _refreshing = null;
    }
  }

  /// send 는 매번 새 요청을 만든다(파일 본문은 한 번 보내면 다시 못 쓴다).
  Future<Response<dynamic>> _authed(Future<Response<dynamic>> Function(Map<String, String> headers) send) async {
    if (session.refreshToken == null) throw SignedOutException();
    Map<String, String> headers() => {'Authorization': 'Bearer ${session.accessToken}'};
    var res = await _send(() => send(headers()));
    if (res.statusCode == 401) {
      await _refresh();
      res = await _send(() => send(headers()));
      if (res.statusCode == 401) {
        await session.signOut();
        throw SignedOutException();
      }
    }
    return res;
  }

  Future<Response<dynamic>> _send(Future<Response<dynamic>> Function() send) async {
    try {
      return await send();
    } on DioException catch (e) {
      if (e.type == DioExceptionType.cancel) rethrow;
      throw ApiException('서버에 연결하지 못했습니다. 네트워크를 확인해 주세요.');
    }
  }

  static ApiException _error(Response<dynamic> res, {required String fallback}) {
    final status = res.statusCode;
    final data = res.data;
    String? detail;
    if (data is Map && data['detail'] is String) {
      detail = data['detail'] as String;
    } else if (data is Map && data['detail'] is List && (data['detail'] as List).isNotEmpty) {
      final first = (data['detail'] as List).first;
      if (first is Map && first['msg'] is String) detail = first['msg'] as String;
    }
    if (detail == null && status == 429) detail = '잠시 뒤에 다시 시도해 주세요(요청이 너무 많습니다).';
    if (detail == null && status != null && status >= 500) detail = '서버 오류입니다($status). 잠시 뒤에 다시 시도해 주세요.';
    return ApiException(detail ?? '$fallback ($status)', status: status);
  }

  // --- BeeMate ---------------------------------------------------------------

  /// 이 설치를 기기로 등록(upsert)한다. 이미 있으면 그대로 — 사용자가 PC 에서 바꾼 이름도 그대로다.
  Future<Device> registerDevice(String name) async {
    final res = await _authed((h) => _dio.post(
          '${session.apiBase}/beemate/devices',
          data: {'client_id': session.clientId, 'name': name, 'platform': 'android'},
          options: Options(headers: h),
        ));
    if (res.statusCode != 200) throw _error(res, fallback: '기기를 등록하지 못했습니다.');
    final device = Device.fromJson(res.data as Map<String, dynamic>);
    await session.saveDeviceId(device.id);
    return device;
  }

  /// 보낼 곳: 즐겨찾기 + 지금 켜진 기기(숨김 제외). 이 폰은 뺀다.
  Future<List<Device>> targets() async {
    final res = await _authed((h) => _dio.get('${session.apiBase}/beemate/devices', options: Options(headers: h)));
    if (res.statusCode != 200) throw _error(res, fallback: '기기 목록을 불러오지 못했습니다.');
    return (res.data as List)
        .map((e) => Device.fromJson(e as Map<String, dynamic>))
        .where((d) => d.id != session.deviceId)
        .toList();
  }

  // --- 받기 (이 폰이 받는 쪽) --------------------------------------------------

  /// 이 폰의 이벤트 스트림(SSE). 붙는 순간 서버가 기기를 찾거나 만들고, 이 폰이 "켜짐" 이 된다.
  /// `data:` 줄의 JSON 만 내보낸다(`hello`·`pending`). 끊기면 스트림이 끝난다 — 다시 붙는 것은 부르는 쪽 몫.
  Stream<Map<String, dynamic>> events({required String name, CancelToken? cancel}) async* {
    final res = await _authed((h) => _dio.get(
          '${session.apiBase}/beemate/events',
          queryParameters: {'client_id': session.clientId, 'name': name, 'platform': 'android'},
          options: Options(
            headers: {...h, 'Accept': 'text/event-stream'},
            responseType: ResponseType.stream,
            receiveTimeout: Duration.zero, // 서버 keepalive 30초 — 스트림은 끝없이 받는다
          ),
          cancelToken: cancel,
        ));
    if (res.statusCode != 200) {
      final body = res.data;
      if (body is ResponseBody) await body.stream.drain<void>();
      throw ApiException('받기 연결에 실패했습니다 (${res.statusCode})', status: res.statusCode);
    }
    final body = res.data as ResponseBody;
    final lines = body.stream.cast<List<int>>().transform(utf8.decoder).transform(const LineSplitter());
    await for (final line in lines) {
      if (!line.startsWith('data:')) continue; // 빈 줄·": ping" 주석
      try {
        final event = jsonDecode(line.substring(5).trim());
        if (event is Map<String, dynamic>) yield event;
      } catch (_) {}
    }
  }

  /// 이 폰으로 온, 아직 안 받은 전송.
  Future<List<Transfer>> pendingTransfers() async {
    final me = session.deviceId;
    if (me == null) return [];
    final res = await _authed((h) => _dio.get('${session.apiBase}/beemate/transfers',
        queryParameters: {'device_id': me}, options: Options(headers: h)));
    if (res.statusCode != 200) throw _error(res, fallback: '받을 목록을 불러오지 못했습니다.');
    return (res.data as List).map((e) => Transfer.fromJson(e as Map<String, dynamic>)).toList();
  }

  /// 내려받아 savePath 에 쓴다(게이트웨이 스트리밍).
  Future<void> downloadTransfer(int id, String savePath, {void Function(int, int)? onProgress}) async {
    final res = await _authed((h) => _dio.download(
          '${session.apiBase}/beemate/transfers/$id/content',
          savePath,
          options: Options(headers: h, receiveTimeout: const Duration(minutes: 5)),
          onReceiveProgress: onProgress,
          deleteOnError: true,
        ));
    if (res.statusCode != 200) {
      try {
        File(savePath).deleteSync();
      } catch (_) {}
      throw ApiException('받지 못했습니다 (${res.statusCode})', status: res.statusCode);
    }
  }

  /// 받음 확인 = 서버에서 지운다.
  Future<void> ackTransfer(int id) async {
    final res = await _authed((h) => _dio.delete('${session.apiBase}/beemate/transfers/$id', options: Options(headers: h)));
    if (res.statusCode != 204 && res.statusCode != 404) throw _error(res, fallback: '받음 확인을 보내지 못했습니다.');
  }

  Future<void> sendFile({
    required String path,
    required String filename,
    required String? mimeType,
    required int toDeviceId,
    void Function(int sent, int total)? onProgress,
    CancelToken? cancel,
  }) async {
    final res = await _authed((h) async {
      final form = FormData.fromMap({
        'file': await MultipartFile.fromFile(
          path,
          filename: filename,
          contentType: mimeType == null ? null : DioMediaType.parse(mimeType),
        ),
        'to_device_id': '$toDeviceId',
        if (session.deviceId != null) 'from_device_id': '${session.deviceId}',
      });
      return _dio.post(
        '${session.apiBase}/beemate/transfers',
        data: form,
        options: Options(headers: h, sendTimeout: null),
        onSendProgress: onProgress,
        cancelToken: cancel,
      );
    });
    if (res.statusCode != 201) throw _error(res, fallback: '보내지 못했습니다.');
  }
}
