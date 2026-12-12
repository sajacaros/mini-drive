import 'package:flutter/material.dart';

import '../app_state.dart';
import '../receiver.dart';
import '../widgets.dart';

/// 이 폰이 받은 파일(앱을 켠 뒤로). 사진·동영상은 갤러리 BeeMate 앨범, 그 밖은 다운로드/BeeMate 에 있다.
class ReceivedScreen extends StatefulWidget {
  const ReceivedScreen({super.key});

  @override
  State<ReceivedScreen> createState() => _ReceivedScreenState();
}

class _ReceivedScreenState extends State<ReceivedScreen> {
  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) => AppScope.of(context).receiver.markSeen());
  }

  @override
  Widget build(BuildContext context) {
    final receiver = AppScope.of(context).receiver;
    return Scaffold(
      appBar: AppBar(title: const Text('받은 항목')),
      body: ListenableBuilder(
        listenable: receiver,
        builder: (context, _) {
          if (receiver.received.isEmpty) {
            return const Center(
              child: Padding(
                padding: EdgeInsets.all(24),
                child: Text('아직 받은 것이 없습니다.\n앱이 켜져 있는 동안 다른 기기에서 이 폰으로 보내면 여기에 쌓입니다.',
                    textAlign: TextAlign.center),
              ),
            );
          }
          return ListView(children: [for (final r in receiver.received) ReceivedTile(item: r)]);
        },
      ),
    );
  }
}

class ReceivedTile extends StatelessWidget {
  const ReceivedTile({super.key, required this.item});

  final Received item;

  @override
  Widget build(BuildContext context) {
    final icon = item.mimeType.startsWith('image/')
        ? Icons.image
        : item.mimeType.startsWith('video/')
            ? Icons.movie
            : Icons.insert_drive_file;
    final where = item.isMedia ? '갤러리 · BeeMate' : '다운로드 · BeeMate';
    return ListTile(
      leading: Icon(icon, size: 32),
      title: Text(item.name, maxLines: 1, overflow: TextOverflow.ellipsis),
      subtitle: Text('${item.from != null ? '${item.from} 에서 · ' : ''}${formatBytes(item.size)} · $where'),
      trailing: const Icon(Icons.open_in_new),
      onTap: () => openItem(context, item),
    );
  }
}

Future<void> openItem(BuildContext context, Received item) async {
  final messenger = ScaffoldMessenger.of(context);
  final ok = await openReceived(item.uri, item.mimeType);
  if (!ok) messenger.showSnackBar(const SnackBar(content: Text('이 파일을 열 앱이 없습니다.')));
}
