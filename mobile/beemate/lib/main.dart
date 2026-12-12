import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:mime/mime.dart';

import 'app_state.dart';
import 'models.dart';
import 'screens/home_screen.dart';
import 'screens/login_screen.dart';
import 'screens/share_screen.dart';

void main() {
  WidgetsFlutterBinding.ensureInitialized();
  runApp(BeeMateApp(state: AppState()));
}

const honey = Color(0xFFF5B301);

class BeeMateApp extends StatefulWidget {
  const BeeMateApp({super.key, required this.state});

  final AppState state;

  @override
  State<BeeMateApp> createState() => _BeeMateAppState();
}

class _BeeMateAppState extends State<BeeMateApp> with WidgetsBindingObserver {
  final _navigator = GlobalKey<NavigatorState>();
  static const _media = MethodChannel('beemate/media');
  AppState get state => widget.state;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _boot();
  }

  Future<void> _boot() async {
    // 먼저 구독해야 load() 가 끝났다는 알림(→ 첫 화면 전환, 로그인돼 있으면 기기 등록)을 받는다
    state.session.addListener(_onSession);
    await state.session.load();
    // 공유 메뉴: 앱이 꺼져 있다가 공유로 켜졌으면 지금, 떠 있을 때 오면 MainActivity 가 shareArrived 로 알린다.
    // 파일은 MainActivity 가 이 앱 캐시에 복사해 둔 것이다(읽을 수 없는 것은 빠지고 dropped 로 센다).
    _media.setMethodCallHandler((call) async {
      if (call.method == 'shareArrived') await _takeShared();
    });
    await _takeShared();
  }

  Future<void> _takeShared() async {
    final Map<Object?, Object?>? res;
    try {
      res = await _media.invokeMethod<Map<Object?, Object?>>('takeShared');
    } catch (_) {
      return;
    }
    if (res == null) return;
    final dropped = res['dropped'] as int? ?? 0;
    final files = [
      for (final f in (res['files'] as List? ?? const []).cast<Map<Object?, Object?>>())
        OutgoingFile(
          path: f['path'] as String,
          name: f['name'] as String,
          size: (f['size'] as num).toInt(),
          mimeType: (f['mime'] as String?) ?? lookupMimeType(f['name'] as String),
        )
    ];
    if (dropped > 0) _snack('파일 $dropped개는 읽을 권한이 없어 뺐습니다.');
    if (files.isEmpty) {
      if (res['text'] == true) _snack('텍스트·링크는 아직 보낼 수 없습니다. 파일을 공유해 주세요.');
      return;
    }
    if (!state.session.loaded || !state.session.signedIn) {
      state.pendingShare.value = files;
      return;
    }
    _openShare(files);
  }

  bool _wasSignedIn = false;

  void _onSession() {
    final signedIn = state.session.signedIn;
    if (signedIn && !_wasSignedIn) _afterSignIn();
    if (!signedIn && _wasSignedIn) {
      state.targets.stop();
      state.receiver.stop();
      _navigator.currentState?.popUntil((r) => r.isFirst);
    }
    _wasSignedIn = signedIn;
    setState(() {});
  }

  void _afterSignIn() {
    _wasSignedIn = true;
    // 등록(기기 id) 뒤에 받기를 연다 — 받기는 내 기기 id 로 밀린 목록을 당긴다
    state.registerThisDevice().then((_) => state.receiver.start()).catchError((_) {}).whenComplete(state.targets.start);
    final pending = state.pendingShare.value;
    if (pending != null) {
      state.pendingShare.value = null;
      WidgetsBinding.instance.addPostFrameCallback((_) => _openShare(pending));
    }
  }

  void _openShare(List<OutgoingFile> files) {
    _navigator.currentState?.push(MaterialPageRoute(builder: (_) => ShareScreen(files: files)));
  }

  void _snack(String msg) {
    final ctx = _navigator.currentContext;
    if (ctx != null) ScaffoldMessenger.of(ctx).showSnackBar(SnackBar(content: Text(msg)));
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState lifecycle) {
    if (!state.session.signedIn) return;
    if (lifecycle == AppLifecycleState.resumed) {
      state.targets.start();
      if (state.session.deviceId != null) state.receiver.start();
    } else if (lifecycle == AppLifecycleState.paused) {
      state.targets.stop();
      state.receiver.stop();
    }
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    _media.setMethodCallHandler(null);
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final session = state.session;
    return AppScope(
      state: state,
      child: MaterialApp(
        title: 'BeeMate',
        navigatorKey: _navigator,
        debugShowCheckedModeBanner: false,
        theme: ThemeData(colorSchemeSeed: honey, useMaterial3: true),
        darkTheme: ThemeData(colorSchemeSeed: honey, brightness: Brightness.dark, useMaterial3: true),
        home: !session.loaded
            ? const Scaffold(body: Center(child: CircularProgressIndicator()))
            : session.signedIn
                ? const HomeScreen()
                : const LoginScreen(),
      ),
    );
  }
}
