import 'package:flutter/material.dart';

import 'app_state.dart';
import 'models.dart';
import 'uploads.dart';

String formatBytes(int n) {
  if (n < 1024) return '$n B';
  if (n < 1024 * 1024) return '${(n / 1024).toStringAsFixed(0)} KB';
  if (n < 1024 * 1024 * 1024) return '${(n / 1024 / 1024).toStringAsFixed(1)} MB';
  return '${(n / 1024 / 1024 / 1024).toStringAsFixed(2)} GB';
}

class OnlineDot extends StatelessWidget {
  const OnlineDot({super.key, required this.online});

  final bool online;

  @override
  Widget build(BuildContext context) => Container(
        width: 9,
        height: 9,
        decoration: BoxDecoration(
          color: online ? Colors.green : Colors.grey,
          shape: BoxShape.circle,
          border: Border.all(color: Theme.of(context).colorScheme.surface, width: 1.5),
        ),
      );
}

IconData platformIcon(String platform) => switch (platform) {
      'android' || 'ios' => Icons.smartphone,
      _ => Icons.computer,
    };

/// 보낼 곳이 없을 때의 안내.
class NoTargetsHint extends StatelessWidget {
  const NoTargetsHint({super.key, this.compact = false});

  final bool compact;

  @override
  Widget build(BuildContext context) => Padding(
        padding: const EdgeInsets.all(12),
        child: Text(
          compact
              ? '다른 기기에서 BeeMate 를 켜 두세요'
              : '보낼 곳이 없습니다.\n다른 폰에서 BeeMate 앱을, PC 에서 드라이브의 BeeMate 탭을 켜 두거나 그 기기에 ★ 를 켜 두세요.',
          textAlign: TextAlign.center,
          style: Theme.of(context).textTheme.bodySmall,
        ),
      );
}

/// 보낼 곳 고르기(바텀시트). 고르면 그 기기를 돌려준다.
Future<Device?> pickTarget(BuildContext context, {String title = '어디로 보낼까요?'}) {
  final targets = AppScope.of(context).targets;
  targets.refresh();
  return showModalBottomSheet<Device>(
    context: context,
    showDragHandle: true,
    builder: (ctx) => ListenableBuilder(
      listenable: targets,
      builder: (ctx, _) {
        final devices = targets.devices;
        return SafeArea(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              Text(title, style: Theme.of(ctx).textTheme.titleMedium),
              const SizedBox(height: 8),
              if (devices.isEmpty && targets.loading) const Padding(padding: EdgeInsets.all(24), child: CircularProgressIndicator()),
              if (devices.isEmpty && !targets.loading) NoTargetsHint(),
              if (devices.any((d) => d.online)) const _SheetLabel('지금 접속 중'),
              for (final d in devices.where((d) => d.online)) _TargetTile(d: d, onTap: () => Navigator.of(ctx).pop(d)),
              if (devices.any((d) => !d.online)) const _SheetLabel('꺼져 있는 ★ 기기 — 켜지면 받습니다'),
              for (final d in devices.where((d) => !d.online)) _TargetTile(d: d, onTap: () => Navigator.of(ctx).pop(d)),
              const SizedBox(height: 8),
            ],
          ),
        );
      },
    ),
  );
}

class _SheetLabel extends StatelessWidget {
  const _SheetLabel(this.text);

  final String text;

  @override
  Widget build(BuildContext context) => Align(
        alignment: Alignment.centerLeft,
        child: Padding(
          padding: const EdgeInsets.fromLTRB(16, 8, 16, 4),
          child: Text(text, style: Theme.of(context).textTheme.labelMedium),
        ),
      );
}

class _TargetTile extends StatelessWidget {
  const _TargetTile({required this.d, required this.onTap});

  final Device d;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) => Opacity(
        opacity: d.online ? 1 : 0.6,
        child: ListTile(
          leading: Stack(children: [
            Icon(platformIcon(d.platform), size: 32),
            Positioned(right: 0, bottom: 0, child: OnlineDot(online: d.online)),
          ]),
          title: Text(d.name),
          subtitle: Text(d.online ? '접속 중' : '꺼져 있음 — 켜지면 받습니다'),
          trailing: d.isFavorite ? const Icon(Icons.star, color: Colors.amber) : null,
          onTap: onTap,
        ),
      );
}

/// 화면 아래의 보내기 진행 표시.
class UploadTray extends StatelessWidget {
  const UploadTray({super.key});

  @override
  Widget build(BuildContext context) {
    final uploads = AppScope.of(context).uploads;
    return ListenableBuilder(
      listenable: uploads,
      builder: (context, _) {
        if (uploads.items.isEmpty) return const SizedBox.shrink();
        final theme = Theme.of(context);
        return Material(
          elevation: 8,
          color: theme.colorScheme.surfaceContainerHigh,
          child: SafeArea(
            top: false,
            child: ConstrainedBox(
              constraints: const BoxConstraints(maxHeight: 220),
              child: ListView(
                shrinkWrap: true,
                padding: const EdgeInsets.symmetric(vertical: 4),
                children: [for (final u in uploads.items.reversed) _UploadRow(u)],
              ),
            ),
          ),
        );
      },
    );
  }
}

class _UploadRow extends StatelessWidget {
  const _UploadRow(this.u);

  final Upload u;

  @override
  Widget build(BuildContext context) {
    final uploads = AppScope.of(context).uploads;
    final theme = Theme.of(context);
    final (icon, color) = switch (u.state) {
      UploadState.done => (Icons.check_circle, Colors.green),
      UploadState.failed => (Icons.error, theme.colorScheme.error),
      _ => (Icons.upload, theme.colorScheme.primary),
    };
    final subtitle = switch (u.state) {
      UploadState.waiting => '기다리는 중 → ${u.target.name}',
      UploadState.sending => '${formatBytes(u.sent)} / ${formatBytes(u.file.size)} → ${u.target.name}',
      UploadState.done => '${u.target.name} 로 보냈습니다',
      UploadState.failed => u.error ?? '보내지 못했습니다',
    };
    return ListTile(
      dense: true,
      leading: Icon(icon, color: color),
      title: Text(u.file.name, maxLines: 1, overflow: TextOverflow.ellipsis),
      subtitle: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(subtitle, maxLines: 2, overflow: TextOverflow.ellipsis),
          if (u.state == UploadState.sending || u.state == UploadState.waiting)
            Padding(
              padding: const EdgeInsets.only(top: 4),
              child: LinearProgressIndicator(value: u.state == UploadState.waiting ? null : u.progress),
            ),
        ],
      ),
      trailing: Row(mainAxisSize: MainAxisSize.min, children: [
        if (u.state == UploadState.failed)
          IconButton(icon: const Icon(Icons.refresh), tooltip: '다시 보내기', onPressed: () => uploads.retry(u)),
        if (u.state != UploadState.done)
          IconButton(icon: const Icon(Icons.close), tooltip: '취소', onPressed: () => uploads.dismiss(u)),
      ]),
    );
  }
}
