import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../app_state.dart';
import '../models.dart';
import '../uploads.dart';
import '../widgets.dart';

/// 다른 앱의 공유 메뉴 → BeeMate 로 들어온 파일(spec 「폰 앱」 B). 기기를 누르면 바로 보내고,
/// 다 보내면 원래 앱으로 돌아갈 수 있게 "닫기" 를 띄운다.
class ShareScreen extends StatefulWidget {
  const ShareScreen({super.key, required this.files});

  final List<OutgoingFile> files;

  @override
  State<ShareScreen> createState() => _ShareScreenState();
}

class _ShareScreenState extends State<ShareScreen> {
  List<Upload>? _sent;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) => AppScope.of(context).targets.refresh());
  }

  void _send(Device d) {
    HapticFeedback.mediumImpact();
    setState(() => _sent = AppScope.of(context).uploads.enqueue(widget.files, d));
  }

  @override
  Widget build(BuildContext context) {
    final app = AppScope.of(context);
    final theme = Theme.of(context);
    final total = widget.files.fold<int>(0, (s, f) => s + f.size);
    return Scaffold(
      appBar: AppBar(title: const Text('BeeMate 로 보내기')),
      body: ListenableBuilder(
        listenable: Listenable.merge([app.targets, app.uploads]),
        builder: (context, _) {
          final sent = _sent;
          return ListView(
            padding: const EdgeInsets.all(16),
            children: [
              Text('파일 ${widget.files.length}개 · ${formatBytes(total)}', style: theme.textTheme.titleMedium),
              const SizedBox(height: 4),
              for (final f in widget.files.take(5))
                Text('• ${f.name}', maxLines: 1, overflow: TextOverflow.ellipsis, style: theme.textTheme.bodySmall),
              if (widget.files.length > 5)
                Text('… 외 ${widget.files.length - 5}개', style: theme.textTheme.bodySmall),
              const Divider(height: 32),
              if (sent == null) ...[
                Text('어디로 보낼까요?', style: theme.textTheme.titleSmall),
                const SizedBox(height: 8),
                if (app.targets.devices.isEmpty && app.targets.loading)
                  const Center(child: Padding(padding: EdgeInsets.all(24), child: CircularProgressIndicator())),
                if (app.targets.devices.isEmpty && !app.targets.loading) const NoTargetsHint(),
                for (final d in app.targets.devices)
                  Opacity(
                    opacity: d.online ? 1 : 0.6,
                    child: Card(
                      child: ListTile(
                        leading: Stack(children: [
                          Icon(platformIcon(d.platform), size: 32),
                          Positioned(right: 0, bottom: 0, child: OnlineDot(online: d.online)),
                        ]),
                        title: Text(d.name),
                        subtitle: Text(d.online ? '접속 중' : '꺼져 있음 — 켜지면 받습니다'),
                        trailing: d.isFavorite ? const Icon(Icons.star, color: Colors.amber) : const Icon(Icons.send),
                        onTap: () => _send(d),
                      ),
                    ),
                  ),
              ] else
                _Progress(sent: sent),
            ],
          );
        },
      ),
    );
  }
}

class _Progress extends StatelessWidget {
  const _Progress({required this.sent});

  final List<Upload> sent;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final done = sent.where((u) => u.state == UploadState.done).length;
    final failed = sent.where((u) => u.state == UploadState.failed).toList();
    final finished = done + failed.length == sent.length;
    final total = sent.fold<int>(0, (s, u) => s + u.file.size);
    final bytes = sent.fold<int>(0, (s, u) => s + (u.state == UploadState.done ? u.file.size : u.sent));
    return Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
      Text(
        finished
            ? (failed.isEmpty ? '${sent.first.target.name} 로 보냈습니다' : '${failed.length}개를 보내지 못했습니다')
            : '${sent.first.target.name} 로 보내는 중… ($done/${sent.length})',
        style: theme.textTheme.titleMedium,
      ),
      const SizedBox(height: 12),
      LinearProgressIndicator(value: total == 0 ? (finished ? 1 : null) : bytes / total),
      const SizedBox(height: 8),
      Text('${formatBytes(bytes)} / ${formatBytes(total)}', style: theme.textTheme.bodySmall),
      for (final u in failed)
        ListTile(
          dense: true,
          leading: Icon(Icons.error, color: theme.colorScheme.error),
          title: Text(u.file.name),
          subtitle: Text(u.error ?? ''),
        ),
      const SizedBox(height: 24),
      if (finished)
        FilledButton(
          onPressed: () => SystemNavigator.pop(),
          child: const Padding(padding: EdgeInsets.symmetric(vertical: 12), child: Text('닫기')),
        )
      else
        OutlinedButton(
          onPressed: () => Navigator.of(context).pop(),
          child: const Text('뒤에서 계속 보내기'),
        ),
    ]);
  }
}
