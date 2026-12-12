/// 서버의 `DeviceResponse`(backend/app/schemas/beemate.py).
class Device {
  Device({
    required this.id,
    required this.name,
    required this.platform,
    required this.isFavorite,
    required this.online,
  });

  final int id;
  final String name;
  final String platform;
  final bool isFavorite;
  final bool online;

  factory Device.fromJson(Map<String, dynamic> j) => Device(
        id: j['id'] as int,
        name: j['name'] as String,
        platform: j['platform'] as String,
        isFavorite: j['is_favorite'] as bool? ?? false,
        online: j['online'] as bool? ?? false,
      );
}

/// 보낼 파일 하나 — 갤러리 항목이든 공유 메뉴로 받은 파일이든.
class OutgoingFile {
  OutgoingFile({required this.path, required this.name, required this.size, this.mimeType});

  final String path;
  final String name;
  final int size;
  final String? mimeType;
}
