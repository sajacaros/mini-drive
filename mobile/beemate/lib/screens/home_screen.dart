import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:image_picker/image_picker.dart';
import 'package:mime/mime.dart';
import 'package:photo_manager/photo_manager.dart';
import 'package:photo_manager_image_provider/photo_manager_image_provider.dart';

import '../app_state.dart';
import '../models.dart';
import '../receiver.dart';
import 'received_screen.dart';
import '../widgets.dart';

/// 최근 사진·동영상 그리드 + 오른쪽 벽(보낼 기기). 길게 눌러 벽에 끌어다 놓으면 보낼 곳을 골라 보낸다(spec 「폰 앱」 A).
/// 눌러서 여러 개 고른 뒤 벽의 기기를 누르거나 아래 "보내기" 로도 보낸다.
class HomeScreen extends StatefulWidget {
  const HomeScreen({super.key});

  @override
  State<HomeScreen> createState() => _HomeScreenState();
}

class _HomeScreenState extends State<HomeScreen> with WidgetsBindingObserver {
  static const _pageSize = 90;

  PermissionState? _permission;
  AssetPathEntity? _all;
  final List<AssetEntity> _assets = [];
  int _page = 0;
  bool _hasMore = true;
  bool _loadingPage = false;
  final Set<String> _selected = {};
  final _scroll = ScrollController();
  bool _dragging = false;
  StreamSubscription<Received>? _arrivalSub;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _scroll.addListener(() {
      if (_scroll.position.pixels > _scroll.position.maxScrollExtent - 800) _loadMore();
    });
    _init();
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _arrivalSub ??= AppScope.of(context).receiver.arrivals.listen(_onArrival);
  }

  /// 받으면 알리고, 사진·동영상이면 그리드 맨 앞에 보이게 다시 읽는다.
  void _onArrival(Received r) {
    if (!mounted) return;
    HapticFeedback.mediumImpact();
    ScaffoldMessenger.of(context).showSnackBar(SnackBar(
      content: Text('${r.from != null ? '${r.from} 에서 ' : ''}"${r.name}" 받음 — ${r.isMedia ? '갤러리' : '다운로드'} BeeMate'),
      action: SnackBarAction(label: '열기', onPressed: () => openItem(context, r)),
    ));
    if (r.isMedia && (_permission?.hasAccess ?? false)) _reload();
  }

  @override
  void dispose() {
    _arrivalSub?.cancel();
    WidgetsBinding.instance.removeObserver(this);
    _scroll.dispose();
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    // 앱 밖에서 찍은 사진이 바로 맨 앞에 보이게
    if (state == AppLifecycleState.resumed && (_permission?.hasAccess ?? false)) _reload();
  }

  Future<void> _init() async {
    final ps = await PhotoManager.requestPermissionExtend();
    if (!mounted) return;
    setState(() => _permission = ps);
    if (ps.hasAccess) await _reload();
  }

  Future<void> _reload() async {
    final paths = await PhotoManager.getAssetPathList(onlyAll: true, type: RequestType.common);
    if (!mounted) return;
    setState(() {
      _all = paths.isEmpty ? null : paths.first;
      _assets.clear();
      _page = 0;
      _hasMore = _all != null;
    });
    await _loadMore();
  }

  Future<void> _loadMore() async {
    final all = _all;
    if (all == null || _loadingPage || !_hasMore) return;
    _loadingPage = true;
    try {
      final page = await all.getAssetListPaged(page: _page, size: _pageSize);
      if (!mounted) return;
      setState(() {
        _assets.addAll(page);
        _page++;
        _hasMore = page.length == _pageSize;
      });
    } finally {
      _loadingPage = false;
    }
  }

  List<AssetEntity> _dragPayload(AssetEntity a) =>
      _selected.contains(a.id) ? _assets.where((x) => _selected.contains(x.id)).toList() : [a];

  Future<void> _send(List<AssetEntity> assets, Device target) async {
    final app = AppScope.of(context);
    final messenger = ScaffoldMessenger.of(context);
    final files = <OutgoingFile>[];
    for (final a in assets) {
      final file = await a.originFile;
      if (file == null) continue;
      final name = await a.titleAsync;
      files.add(OutgoingFile(
        path: file.path,
        name: name.isEmpty ? file.uri.pathSegments.last : name,
        size: await file.length(),
        mimeType: a.mimeType ?? lookupMimeType(name),
      ));
    }
    if (files.isEmpty) {
      messenger.showSnackBar(const SnackBar(content: Text('파일을 읽지 못했습니다.')));
      return;
    }
    HapticFeedback.mediumImpact();
    app.uploads.enqueue(files, target);
    if (mounted) setState(_selected.clear);
  }

  /// 찍어서 바로 보내기 — 찍은 사진은 갤러리(Pictures/BeeMate)에도 남기고, 보낼 곳을 고르면 보낸다.
  Future<void> _takePhoto() async {
    final app = AppScope.of(context);
    final messenger = ScaffoldMessenger.of(context);
    final XFile? shot;
    try {
      shot = await ImagePicker().pickImage(source: ImageSource.camera, requestFullMetadata: true);
    } catch (e) {
      messenger.showSnackBar(SnackBar(content: Text('카메라를 열지 못했습니다: $e')));
      return;
    }
    if (shot == null || !mounted) return;
    final now = DateTime.now();
    String two(int n) => n.toString().padLeft(2, '0');
    final name = 'BeeMate_${now.year}${two(now.month)}${two(now.day)}_${two(now.hour)}${two(now.minute)}${two(now.second)}.jpg';
    try {
      await saveToMediaStore(shot.path, name, 'image/jpeg');
      if (_permission?.hasAccess ?? false) unawaited(_reload());
    } catch (_) {
      // 갤러리 저장 실패해도 보내기는 한다
    }
    if (!mounted) return;
    final target = await pickTarget(context);
    if (target == null) {
      messenger.showSnackBar(const SnackBar(content: Text('보내지 않았습니다 — 사진은 갤러리 BeeMate 앨범에 있습니다.')));
      return;
    }
    HapticFeedback.mediumImpact();
    app.uploads.enqueue([
      OutgoingFile(path: shot.path, name: name, size: await shot.length(), mimeType: 'image/jpeg'),
    ], target);
  }

  /// 벽에 놓으면 — 어느 기기 칸에 놓였든 보낼 곳을 고르게 한다(잘못 놓아 엉뚱한 기기로 가지 않게).
  Future<void> _dropOnWall(List<AssetEntity> assets) async {
    final target = await pickTarget(context, title: '${assets.length}개, 어디로 보낼까요?');
    if (target == null || !mounted) return;
    await _send(assets, target);
  }

  Future<void> _sendSelected() async {
    final target = await pickTarget(context);
    if (target == null || !mounted) return;
    await _send(_assets.where((a) => _selected.contains(a.id)).toList(), target);
  }

  Future<void> _menu(String action) async {
    final app = AppScope.of(context);
    if (action == 'logout') {
      await app.api.logout();
    } else if (action == 'about') {
      showAboutDialog(
        context: context,
        applicationName: 'BeeMate',
        children: [
          Text('서버: ${app.session.server}'),
          Text('계정: ${app.session.email ?? '-'}'),
          Text('이 기기 id: ${app.session.deviceId ?? '-'}'),
          const SizedBox(height: 8),
          const Text('이 폰의 이름·★·표시 여부는 PC 의 BeeMate 탭 기기 관리에서 바꿉니다.'),
        ],
      );
    }
  }

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    return Scaffold(
      appBar: AppBar(
        title: _selected.isEmpty ? const _Title() : Text('${_selected.length}개 선택'),
        leading: _selected.isEmpty
            ? null
            : IconButton(icon: const Icon(Icons.close), onPressed: () => setState(_selected.clear)),
        actions: [
          const _InboxButton(),
          IconButton(icon: const Icon(Icons.refresh), tooltip: '새로 고침', onPressed: () {
            app.targets.refresh();
            if (_permission?.hasAccess ?? false) _reload();
          }),
          PopupMenuButton<String>(
            onSelected: _menu,
            itemBuilder: (_) => const [
              PopupMenuItem(value: 'about', child: Text('정보')),
              PopupMenuItem(value: 'logout', child: Text('로그아웃')),
            ],
          ),
        ],
      ),
      body: Row(
        children: [
          Expanded(child: _grid()),
          _DeviceWall(
            highlight: _dragging,
            selectedCount: _selected.length,
            onDrop: _dropOnWall,
            onTapSend: (d) => _send(_assets.where((a) => _selected.contains(a.id)).toList(), d),
          ),
        ],
      ),
      bottomNavigationBar: const UploadTray(),
      // 오른쪽 벽을 가리지 않게 왼쪽 아래
      floatingActionButtonLocation: FloatingActionButtonLocation.startFloat,
      floatingActionButton: _selected.isEmpty
          ? FloatingActionButton.extended(
              heroTag: 'camera',
              onPressed: _takePhoto,
              icon: const Icon(Icons.photo_camera),
              label: const Text('찍어서 보내기'),
            )
          : FloatingActionButton.extended(
              onPressed: _sendSelected,
              icon: const Icon(Icons.send),
              label: Text('${_selected.length}개 보내기'),
            ),
    );
  }

  Widget _grid() {
    final ps = _permission;
    if (ps == null) return const Center(child: CircularProgressIndicator());
    if (!ps.hasAccess) {
      return Center(
        child: Padding(
          padding: const EdgeInsets.all(24),
          child: Column(mainAxisSize: MainAxisSize.min, children: [
            const Text('사진·동영상 접근을 허용하면 최근 항목을 바로 끌어 보낼 수 있습니다.\n'
                '다른 앱의 공유 메뉴 → BeeMate 는 허용하지 않아도 됩니다.', textAlign: TextAlign.center),
            const SizedBox(height: 12),
            FilledButton(onPressed: () async {
              await PhotoManager.openSetting();
            }, child: const Text('설정 열기')),
            TextButton(onPressed: _init, child: const Text('다시 확인')),
          ]),
        ),
      );
    }
    if (_assets.isEmpty) {
      return Center(child: _hasMore ? const CircularProgressIndicator() : const Text('사진·동영상이 없습니다.'));
    }
    return GridView.builder(
      controller: _scroll,
      padding: const EdgeInsets.all(2),
      gridDelegate: const SliverGridDelegateWithFixedCrossAxisCount(crossAxisCount: 3, mainAxisSpacing: 2, crossAxisSpacing: 2),
      itemCount: _assets.length,
      itemBuilder: (context, i) {
        final a = _assets[i];
        final selected = _selected.contains(a.id);
        final tile = _Thumb(asset: a, selected: selected);
        return LongPressDraggable<List<AssetEntity>>(
          data: _dragPayload(a),
          hapticFeedbackOnStart: true,
          onDragStarted: () => setState(() => _dragging = true),
          onDragEnd: (_) => setState(() => _dragging = false),
          feedback: _DragFeedback(asset: a, count: _dragPayload(a).length),
          childWhenDragging: Opacity(opacity: 0.4, child: tile),
          child: GestureDetector(
            onTap: () => setState(() => selected ? _selected.remove(a.id) : _selected.add(a.id)),
            child: tile,
          ),
        );
      },
    );
  }
}

class _Thumb extends StatelessWidget {
  const _Thumb({required this.asset, required this.selected});

  final AssetEntity asset;
  final bool selected;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Stack(fit: StackFit.expand, children: [
      AssetEntityImage(
        asset,
        isOriginal: false,
        thumbnailSize: const ThumbnailSize.square(240),
        fit: BoxFit.cover,
        errorBuilder: (_, _, _) => const ColoredBox(color: Colors.black12, child: Icon(Icons.broken_image)),
      ),
      if (asset.type == AssetType.video)
        Positioned(
          left: 4,
          bottom: 4,
          child: Text(_duration(asset.videoDuration),
              style: const TextStyle(color: Colors.white, fontSize: 12, shadows: [Shadow(blurRadius: 3)])),
        ),
      if (selected) ...[
        ColoredBox(color: scheme.primary.withValues(alpha: 0.35)),
        Positioned(top: 4, right: 4, child: Icon(Icons.check_circle, color: scheme.onPrimary)),
      ],
    ]);
  }

  static String _duration(Duration d) {
    final m = d.inMinutes;
    final s = d.inSeconds % 60;
    return '$m:${s.toString().padLeft(2, '0')}';
  }
}

class _DragFeedback extends StatelessWidget {
  const _DragFeedback({required this.asset, required this.count});

  final AssetEntity asset;
  final int count;

  @override
  Widget build(BuildContext context) => Material(
        color: Colors.transparent,
        child: Stack(clipBehavior: Clip.none, children: [
          ClipRRect(
            borderRadius: BorderRadius.circular(10),
            child: SizedBox(
              width: 88,
              height: 88,
              child: AssetEntityImage(asset, isOriginal: false, thumbnailSize: const ThumbnailSize.square(200), fit: BoxFit.cover),
            ),
          ),
          if (count > 1)
            Positioned(
              right: -8,
              top: -8,
              child: CircleAvatar(radius: 14, child: Text('$count', style: const TextStyle(fontSize: 12))),
            ),
        ]),
      );
}

/// 오른쪽 벽 — 통째로 놓는 곳 하나. 놓으면 보낼 곳을 고른다. 칸에는 보낼 수 있는 기기를 보여 주고,
/// 고른 것이 있으면 기기 칸을 눌러 바로 보낸다.
class _DeviceWall extends StatelessWidget {
  const _DeviceWall({
    required this.highlight,
    required this.selectedCount,
    required this.onDrop,
    required this.onTapSend,
  });

  final bool highlight;
  final int selectedCount;
  final void Function(List<AssetEntity>) onDrop;
  final void Function(Device) onTapSend;

  @override
  Widget build(BuildContext context) {
    final targets = AppScope.of(context).targets;
    final scheme = Theme.of(context).colorScheme;
    return DragTarget<List<AssetEntity>>(
      onWillAcceptWithDetails: (_) {
        HapticFeedback.selectionClick();
        return true;
      },
      onAcceptWithDetails: (d) => onDrop(d.data),
      builder: (context, candidates, _) {
        final over = candidates.isNotEmpty;
        return AnimatedContainer(
          duration: const Duration(milliseconds: 150),
          width: highlight ? 112 : 92,
          decoration: BoxDecoration(
            color: over ? scheme.primary : (highlight ? scheme.primaryContainer : scheme.surfaceContainerHighest),
          ),
          child: ListenableBuilder(
            listenable: targets,
            builder: (context, _) {
              final devices = targets.devices;
              final labelStyle = Theme.of(context).textTheme.labelSmall?.copyWith(color: over ? scheme.onPrimary : null);
              return Column(children: [
                Padding(
                  padding: const EdgeInsets.fromLTRB(4, 8, 4, 4),
                  child: Text(
                    over ? '놓고 고르기' : (highlight ? '여기에 놓기' : '보낼 곳'),
                    style: labelStyle,
                    textAlign: TextAlign.center,
                  ),
                ),
                if (devices.isEmpty)
                  Expanded(
                    child: targets.loading
                        ? const Center(child: CircularProgressIndicator())
                        : SingleChildScrollView(child: NoTargetsHint(compact: true)),
                  )
                else
                  for (final d in devices)
                    Expanded(
                      child: _WallSlot(
                        device: d,
                        dim: over,
                        onTap: selectedCount > 0 ? () => onTapSend(d) : null,
                      ),
                    ),
                if (targets.error != null && devices.isEmpty)
                  Padding(
                    padding: const EdgeInsets.all(6),
                    child: Text(targets.error!, style: TextStyle(fontSize: 11, color: scheme.error), textAlign: TextAlign.center),
                  ),
              ]);
            },
          ),
        );
      },
    );
  }
}

class _WallSlot extends StatelessWidget {
  const _WallSlot({required this.device, required this.dim, this.onTap});

  final Device device;
  /// 끌어서 벽 위에 있을 때 — 칸은 뒤로 물러나 보이게(놓는 곳은 벽 전체)
  final bool dim;
  final VoidCallback? onTap;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final slot = Padding(
      padding: const EdgeInsets.fromLTRB(6, 3, 6, 3),
      // 칸 폭은 이름 길이와 상관없이 벽 너비로
      child: Material(
        color: scheme.surface,
        borderRadius: BorderRadius.circular(14),
        child: InkWell(
          borderRadius: BorderRadius.circular(14),
          onTap: onTap,
          child: Container(
            width: double.infinity,
            padding: const EdgeInsets.all(6),
            child: Column(mainAxisAlignment: MainAxisAlignment.center, children: [
              Stack(clipBehavior: Clip.none, children: [
                Icon(platformIcon(device.platform), size: 30, color: scheme.onSurface),
                Positioned(right: -2, bottom: -2, child: OnlineDot(online: device.online)),
                if (device.isFavorite)
                  const Positioned(right: -8, top: -8, child: Icon(Icons.star, size: 14, color: Colors.amber)),
              ]),
              const SizedBox(height: 6),
              Text(
                device.name,
                textAlign: TextAlign.center,
                maxLines: 3,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(fontSize: 11, color: scheme.onSurface),
              ),
            ]),
          ),
        ),
      ),
    );
    // 꺼져 있는 ★ 기기는 흐리게(켜지면 받는다). 끌어서 벽 위에 있을 때도 흐리게.
    return device.online && !dim ? slot : Opacity(opacity: dim ? 0.35 : 0.5, child: slot);
  }
}

/// 제목 + 받기 상태(켜짐이면 다른 기기의 "보낼 곳" 에 이 폰이 보인다). 받는 중이면 진행률.
class _Title extends StatelessWidget {
  const _Title();

  @override
  Widget build(BuildContext context) {
    final receiver = AppScope.of(context).receiver;
    return ListenableBuilder(
      listenable: receiver,
      builder: (context, _) {
        final small = Theme.of(context).textTheme.labelSmall;
        final receiving = receiver.receiving;
        return Column(crossAxisAlignment: CrossAxisAlignment.start, mainAxisSize: MainAxisSize.min, children: [
          const Text('BeeMate'),
          Row(mainAxisSize: MainAxisSize.min, children: [
            OnlineDot(online: receiver.connected),
            const SizedBox(width: 4),
            Flexible(
              child: Text(
                receiving != null
                    ? '받는 중 · $receiving (${formatBytes(receiver.receivingDone)}/${formatBytes(receiver.receivingTotal)})'
                    : receiver.connected
                        ? '받기 켜짐'
                        : '받기 연결 중…',
                style: small,
                overflow: TextOverflow.ellipsis,
              ),
            ),
          ]),
        ]);
      },
    );
  }
}

class _InboxButton extends StatelessWidget {
  const _InboxButton();

  @override
  Widget build(BuildContext context) {
    final receiver = AppScope.of(context).receiver;
    return ListenableBuilder(
      listenable: receiver,
      builder: (context, _) => IconButton(
        tooltip: '받은 항목',
        icon: Badge(
          isLabelVisible: receiver.unseen > 0,
          label: Text('${receiver.unseen}'),
          child: const Icon(Icons.inbox),
        ),
        onPressed: () => Navigator.of(context).push(MaterialPageRoute(builder: (_) => const ReceivedScreen())),
      ),
    );
  }
}
