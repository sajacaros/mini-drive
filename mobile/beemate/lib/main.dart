import 'dart:async';
import 'dart:io';

import 'package:flutter/material.dart';
import 'package:mime/mime.dart';
import 'package:path/path.dart' as p;
import 'package:receive_sharing_intent/receive_sharing_intent.dart';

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
  StreamSubscription<List<SharedMediaFile>>? _shareSub;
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
    // 공유 메뉴: 앱이 꺼져 있다가 공유로 켜진 경우(initial)와 이미 떠 있을 때(stream)
    _shareSub = ReceiveSharingIntent.instance.getMediaStream().listen(_onShared);
    _onShared(await ReceiveSharingIntent.instance.getInitialMedia());
  }

  bool _wasSignedIn = false;

  void _onSession() {
    final signedIn = state.session.signedIn;
    if (signedIn && !_wasSignedIn) _afterSignIn();
    if (!signedIn && _wasSignedIn) {
      state.targets.stop();
      _navigator.currentState?.popUntil((r) => r.isFirst);
    }
    _wasSignedIn = signedIn;
    setState(() {});
  }

  void _afterSignIn() {
    _wasSignedIn = true;
    state.registerThisDevice().whenComplete(state.targets.start).catchError((_) {});
    final pending = state.pendingShare.value;
    if (pending != null) {
      state.pendingShare.value = null;
      WidgetsBinding.instance.addPostFrameCallback((_) => _openShare(pending));
    }
  }

  void _onShared(List<SharedMediaFile> shared) {
    if (shared.isEmpty) return;
    ReceiveSharingIntent.instance.reset();
    final files = <OutgoingFile>[];
    for (final s in shared) {
      if (s.type == SharedMediaType.text || s.type == SharedMediaType.url) continue;
      final f = File(s.path);
      if (!f.existsSync()) continue;
      final name = p.basename(s.path);
      files.add(OutgoingFile(
        path: s.path,
        name: name,
        size: f.lengthSync(),
        mimeType: s.mimeType ?? lookupMimeType(name),
      ));
    }
    if (files.isEmpty) {
      _snack('텍스트·링크는 아직 보낼 수 없습니다. 파일을 공유해 주세요.');
      return;
    }
    if (!state.session.loaded || !state.session.signedIn) {
      state.pendingShare.value = files;
      return;
    }
    _openShare(files);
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
    } else if (lifecycle == AppLifecycleState.paused) {
      state.targets.stop();
    }
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    _shareSub?.cancel();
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
