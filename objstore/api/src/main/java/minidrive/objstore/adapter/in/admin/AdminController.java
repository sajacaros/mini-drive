package minidrive.objstore.adapter.in.admin;

import java.util.Map;
import minidrive.objstore.application.port.in.GarbageCollectionUseCase;
import minidrive.objstore.application.port.in.UploadExpiryUseCase;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * 운영용 동작. 경로 접두어 /_objstore 는 '_' 가 들어가 버킷 이름이 될 수 없으므로 S3 경로와 겹치지 않는다.
 * S3 와 같은 SigV4 서명이 필요하다(관리자 키 쌍).
 */
@RestController
class AdminController {

    private final GarbageCollectionUseCase gc;
    private final UploadExpiryUseCase uploadExpiry;

    AdminController(GarbageCollectionUseCase gc, UploadExpiryUseCase uploadExpiry) {
        this.gc = gc;
        this.uploadExpiry = uploadExpiry;
    }

    @PostMapping("/_objstore/expire-uploads")
    Map<String, Integer> expireUploads() {
        return Map.of("aborted", uploadExpiry.abortExpiredUploads());
    }

    @PostMapping("/_objstore/gc")
    GarbageCollectionUseCase.Report collectGarbage() {
        return gc.collect();
    }
}
