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

/// 탐색기처럼 — 앨범(폴더) 목록 → 앨범 안의 사진·동영상. 그리드·이름 목록을 오간다(앱바 버튼, 기억함).
/// 처음에는 "최근 항목" 앨범이 열려 있고, 위쪽 경로의 "앨범" 이나 뒤로 가기로 앨범 목록에 간다.
/// 오른쪽 벽(보낼 기기)에 길게 눌러 끌어다 놓으면 보낼 곳을 골라 보낸다(spec 「폰 앱」 A).
/// 눌러서 여러 개 고른 뒤 벽의 기기를 누르거나 아래 "보내기" 로도 보낸다. 고른 것은 앨범을 오가도 남는다.
class HomeScreen extends StatefulWidget {
  const HomeScreen({super.key});

  @override
  State<HomeScreen> createState() => _HomeScreenState();
}

class _HomeScreenState extends State<HomeScreen> with WidgetsBindingObserver {
  static const _pageSize = 90;
  /// 왼쪽 아래 버튼(찍어서 보내기·N개 보내기)이 마지막 줄을 가리지 않게
  static const _fabSpace = 88.0;

  PermissionState? _permission;
  /// 앨범 목록(첫째가 "최근 항목"). 각 앨범의 개수·표지는 처음 그릴 때 한 번 읽어 둔다.
  List<AssetPathEntity> _albums = [];
  final Map<String, Future<(int, AssetEntity?)>> _albumInfo = {};
  /// 지금 연 앨범. null 이면 앨범 목록.
  AssetPathEntity? _album;
  final List<AssetEntity> _assets = [];
  int _page = 0;
  bool _hasMore = true;
  bool _loadingPage = false;
  /// 고른 항목 — 앨범을 오가도 남도록 id → 항목.
  final Map<String, AssetEntity> _selected = {};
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

  /// 앨범 목록을 다시 읽고, 열어 둔 앨범(처음이면 "최근 항목")을 처음부터 다시 읽는다.
  Future<void> _reload() async {
    // 앨범 안도 최신순(안드로이드 기본은 앨범마다 제각각이라 오래된 것부터인 경우가 있다)
    final paths = await PhotoManager.getAssetPathList(
      type: RequestType.common,
      filterOption: FilterOptionGroup(orders: [const OrderOption(type: OrderOptionType.createDate, asc: false)]),
    );
    if (!mounted) return;
    final firstLoad = _albums.isEmpty && _album == null;
    final openId = _album?.id;
    setState(() {
      _albums = paths;
      _albumInfo.clear();
      if (firstLoad) {
        _album = paths.isEmpty ? null : paths.first;
      } else if (openId != null) {
        // 앨범이 지워졌으면 목록으로
        _album = paths.where((p) => p.id == openId).firstOrNull;
      }
    });
    await _openAlbum(_album);
  }

  /// 앨범을 연다(null = 앨범 목록).
  Future<void> _openAlbum(AssetPathEntity? album) async {
    setState(() {
      _album = album;
      _assets.clear();
      _page = 0;
      _hasMore = album != null;
    });
    await _loadMore();
  }

  Future<(int, AssetEntity?)> _infoOf(AssetPathEntity a) => _albumInfo.putIfAbsent(a.id, () async {
        final count = await a.assetCountAsync;
        final cover = count == 0 ? null : (await a.getAssetListRange(start: 0, end: 1)).firstOrNull;
        return (count, cover);
      });

  static String albumName(AssetPathEntity a) => a.isAll ? '최근 항목' : a.name;

  Future<void> _loadMore() async {
    final album = _album;
    if (album == null || _loadingPage || !_hasMore) return;
    _loadingPage = true;
    try {
      final page = await album.getAssetListPaged(page: _page, size: _pageSize);
      if (!mounted || _album?.id != album.id) return; // 그 사이 다른 앨범을 열었다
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

  List<AssetEntity> _dragPayload(AssetEntity a) => _selected.containsKey(a.id) ? _selected.values.toList() : [a];

  void _toggle(AssetEntity a) => setState(() => _selected.containsKey(a.id) ? _selected.remove(a.id) : _selected[a.id] = a);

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
    // 보낸 것만 고르기에서 뺀다 — 고르지 않은 한 장을 끌어 보냈으면 고른 것은 그대로 남는다
    if (mounted) setState(() => _selected.removeWhere((id, _) => assets.any((a) => a.id == id)));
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
    await _send(_selected.values.toList(), target);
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
          IconButton(
            icon: Icon(app.session.listView ? Icons.grid_view : Icons.view_list),
            tooltip: app.session.listView ? '그리드로 보기' : '목록으로 보기',
            onPressed: () async {
              await app.session.saveListView(!app.session.listView);
              if (mounted) setState(() {});
            },
          ),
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
          Expanded(
            child: PopScope(
              // 앨범 안에서 뒤로 가기 = 앨범 목록(탐색기의 상위 폴더). 고른 것이 있으면 먼저 고르기를 푼다.
              canPop: _album == null && _selected.isEmpty,
              onPopInvokedWithResult: (didPop, _) {
                if (didPop) return;
                if (_selected.isNotEmpty) {
                  setState(_selected.clear);
                } else {
                  _openAlbum(null);
                }
              },
              child: Column(children: [
                if (_permission?.hasAccess ?? false) _pathBar(),
                Expanded(child: _browser(app.session.listView)),
              ]),
            ),
          ),
          _DeviceWall(
            highlight: _dragging,
            selectedCount: _selected.length,
            onDrop: _dropOnWall,
            onTapSend: (d) => _send(_selected.values.toList(), d),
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

  /// 경로 — "앨범 › 최근 항목 (123)". "앨범" 을 누르면 앨범 목록.
  Widget _pathBar() {
    final theme = Theme.of(context);
    final album = _album;
    return Material(
      color: theme.colorScheme.surface,
      child: SizedBox(
        height: 40,
        child: Row(children: [
          const SizedBox(width: 4),
          TextButton.icon(
            onPressed: album == null ? null : () => _openAlbum(null),
            icon: const Icon(Icons.photo_library_outlined, size: 18),
            label: const Text('앨범'),
          ),
          if (album != null) ...[
            const Icon(Icons.chevron_right, size: 18),
            const SizedBox(width: 4),
            Flexible(
              child: FutureBuilder<(int, AssetEntity?)>(
                future: _infoOf(album),
                builder: (_, snap) => Text(
                  '${albumName(album)}${snap.hasData ? ' (${snap.data!.$1})' : ''}',
                  style: theme.textTheme.titleSmall,
                  overflow: TextOverflow.ellipsis,
                ),
              ),
            ),
          ],
        ]),
      ),
    );
  }

  Widget _browser(bool list) {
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
    if (_album == null) return list ? _albumList() : _albumGrid();
    if (_assets.isEmpty) {
      return Center(child: _hasMore ? const CircularProgressIndicator() : const Text('사진·동영상이 없습니다.'));
    }
    return list ? _assetList() : _assetGrid();
  }

  // --- 앨범 목록 -------------------------------------------------------------------

  Widget _albumGrid() {
    if (_albums.isEmpty) return const Center(child: Text('앨범이 없습니다.'));
    return GridView.builder(
      key: const PageStorageKey('albums-grid'),
      padding: const EdgeInsets.fromLTRB(8, 8, 8, _fabSpace),
      gridDelegate: const SliverGridDelegateWithFixedCrossAxisCount(
          crossAxisCount: 2, mainAxisSpacing: 8, crossAxisSpacing: 8, childAspectRatio: 0.82),
      itemCount: _albums.length,
      itemBuilder: (context, i) {
        final a = _albums[i];
        return InkWell(
          borderRadius: BorderRadius.circular(12),
          onTap: () => _openAlbum(a),
          child: FutureBuilder<(int, AssetEntity?)>(
            future: _infoOf(a),
            builder: (context, snap) => Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
              Expanded(
                child: ClipRRect(
                  borderRadius: BorderRadius.circular(12),
                  child: SizedBox.expand(child: _Cover(asset: snap.data?.$2)),
                ),
              ),
              const SizedBox(height: 4),
              Text(albumName(a), maxLines: 1, overflow: TextOverflow.ellipsis,
                  style: Theme.of(context).textTheme.titleSmall),
              Text(snap.hasData ? '${snap.data!.$1}개' : ' ', style: Theme.of(context).textTheme.bodySmall),
            ]),
          ),
        );
      },
    );
  }

  Widget _albumList() {
    if (_albums.isEmpty) return const Center(child: Text('앨범이 없습니다.'));
    return ListView.builder(
      key: const PageStorageKey('albums-list'),
      padding: const EdgeInsets.only(bottom: _fabSpace),
      itemCount: _albums.length,
      itemBuilder: (context, i) {
        final a = _albums[i];
        return FutureBuilder<(int, AssetEntity?)>(
          future: _infoOf(a),
          builder: (context, snap) => ListTile(
            leading: ClipRRect(
              borderRadius: BorderRadius.circular(8),
              child: SizedBox(width: 48, height: 48, child: _Cover(asset: snap.data?.$2)),
            ),
            title: Text(albumName(a), maxLines: 1, overflow: TextOverflow.ellipsis),
            subtitle: Text(snap.hasData ? '${snap.data!.$1}개' : ''),
            trailing: const Icon(Icons.chevron_right),
            onTap: () => _openAlbum(a),
          ),
        );
      },
    );
  }

  // --- 앨범 안 -------------------------------------------------------------------

  /// 길게 눌러 끌기 + 눌러서 고르기 — 그리드 칸과 목록 줄이 같이 쓴다.
  Widget _draggable(AssetEntity a, Widget child) => LongPressDraggable<List<AssetEntity>>(
        data: _dragPayload(a),
        hapticFeedbackOnStart: true,
        onDragStarted: () => setState(() => _dragging = true),
        onDragEnd: (_) => setState(() => _dragging = false),
        feedback: _DragFeedback(asset: a, count: _dragPayload(a).length),
        childWhenDragging: Opacity(opacity: 0.4, child: child),
        // 목록 줄의 빈 곳을 눌러도 고르게
        child: GestureDetector(behavior: HitTestBehavior.opaque, onTap: () => _toggle(a), child: child),
      );

  Widget _assetGrid() => GridView.builder(
        key: PageStorageKey('grid-${_album!.id}'),
        controller: _scroll,
        padding: const EdgeInsets.fromLTRB(2, 2, 2, _fabSpace),
        gridDelegate: const SliverGridDelegateWithFixedCrossAxisCount(crossAxisCount: 3, mainAxisSpacing: 2, crossAxisSpacing: 2),
        itemCount: _assets.length,
        itemBuilder: (context, i) {
          final a = _assets[i];
          return _draggable(a, _Thumb(asset: a, selected: _selected.containsKey(a.id)));
        },
      );

  Widget _assetList() => ListView.builder(
        key: PageStorageKey('list-${_album!.id}'),
        controller: _scroll,
        padding: const EdgeInsets.only(bottom: _fabSpace),
        itemExtent: 68,
        itemCount: _assets.length,
        itemBuilder: (context, i) {
          final a = _assets[i];
          return _draggable(a, _AssetRow(asset: a, selected: _selected.containsKey(a.id)));
        },
      );
}

/// 앨범 표지 — 첫 항목의 썸네일, 없으면 폴더 아이콘.
class _Cover extends StatelessWidget {
  const _Cover({required this.asset});

  final AssetEntity? asset;

  @override
  Widget build(BuildContext context) {
    final a = asset;
    final bg = Theme.of(context).colorScheme.surfaceContainerHighest;
    if (a == null) return ColoredBox(color: bg, child: const Icon(Icons.folder_outlined, size: 32));
    return AssetEntityImage(
      a,
      isOriginal: false,
      thumbnailSize: const ThumbnailSize.square(240),
      fit: BoxFit.cover,
      errorBuilder: (_, _, _) => ColoredBox(color: bg, child: const Icon(Icons.folder_outlined)),
    );
  }
}

/// 이름 목록의 한 줄 — 썸네일, 이름, 날짜 · 크기(가로×세로) 또는 길이.
class _AssetRow extends StatelessWidget {
  const _AssetRow({required this.asset, required this.selected});

  final AssetEntity asset;
  final bool selected;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final d = asset.createDateTime;
    String two(int n) => n.toString().padLeft(2, '0');
    final date = '${d.year}.${two(d.month)}.${two(d.day)} ${two(d.hour)}:${two(d.minute)}';
    final detail = asset.type == AssetType.video
        ? _Thumb._duration(asset.videoDuration)
        : '${asset.width}×${asset.height}';
    return Material(
      color: selected ? scheme.primaryContainer : Colors.transparent,
      child: Row(children: [
        const SizedBox(width: 8),
        ClipRRect(
          borderRadius: BorderRadius.circular(6),
          child: SizedBox(width: 52, height: 52, child: _Thumb(asset: asset, selected: false)),
        ),
        const SizedBox(width: 12),
        Expanded(
          child: Column(mainAxisAlignment: MainAxisAlignment.center, crossAxisAlignment: CrossAxisAlignment.start, children: [
            Text(asset.title ?? '', maxLines: 1, overflow: TextOverflow.ellipsis),
            const SizedBox(height: 2),
            Text('$date · $detail', style: Theme.of(context).textTheme.bodySmall),
          ]),
        ),
        if (selected) Padding(padding: const EdgeInsets.only(right: 12), child: Icon(Icons.check_circle, color: scheme.primary)),
      ]),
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
