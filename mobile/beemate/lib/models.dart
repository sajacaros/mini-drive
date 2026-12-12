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

/// 서버의 `TransferResponse` — 이 폰으로 온 전송.
class Transfer {
  Transfer({required this.id, required this.fromDeviceId, required this.name, required this.mimeType, required this.size});

  final int id;
  final int? fromDeviceId;
  final String name;
  final String mimeType;
  final int size;

  factory Transfer.fromJson(Map<String, dynamic> j) => Transfer(
        id: j['id'] as int,
        fromDeviceId: j['from_device_id'] as int?,
        name: j['name'] as String,
        mimeType: j['mime_type'] as String,
        size: j['size'] as int,
      );
}
