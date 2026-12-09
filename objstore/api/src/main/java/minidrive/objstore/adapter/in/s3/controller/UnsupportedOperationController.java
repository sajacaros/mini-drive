package minidrive.objstore.adapter.in.s3.controller;

import minidrive.objstore.adapter.in.s3.error.S3ErrorCode;
import minidrive.objstore.adapter.in.s3.error.S3Exception;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/** 위 컨트롤러들이 받지 않은 나머지 요청. 1차 범위(spec/objstore-design.md 1절) 밖의 S3 API 다. */
@RestController
class UnsupportedOperationController {

    @RequestMapping("/**")
    void unsupported() {
        throw new S3Exception(S3ErrorCode.NOT_IMPLEMENTED, "지원하지 않는 S3 동작이다");
    }
}
