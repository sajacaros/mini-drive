package minidrive.objstore.adapter.in.s3.error;

import jakarta.servlet.http.HttpServletRequest;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import minidrive.objstore.adapter.in.s3.request.VersionHeaders;
import org.springframework.http.HttpHeaders;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.ExceptionHandler;
import org.springframework.web.bind.annotation.RestControllerAdvice;

/** 컨트롤러에서 나온 예외를 S3 오류 응답으로 바꾼다. */
@RestControllerAdvice
class S3ExceptionHandler {

    private static final Logger log = LoggerFactory.getLogger(S3ExceptionHandler.class);

    @ExceptionHandler(ObjstoreException.class)
    ResponseEntity<byte[]> domain(ObjstoreException e, HttpServletRequest request) {
        if (e.type() == ErrorType.STORAGE_UNAVAILABLE) {
            log.error("데이터 저장소 오류: {} {}", request.getMethod(), request.getRequestURI(), e);
        }
        HttpHeaders headers = new HttpHeaders();
        if (e.type() == ErrorType.OBJECT_DELETED || e.type() == ErrorType.VERSION_IS_DELETE_MARKER) {
            headers.set(VersionHeaders.DELETE_MARKER, "true");
        }
        return S3ErrorResponder.entity(request, S3ErrorCode.of(e.type()), e.getMessage(), headers);
    }

    @ExceptionHandler(S3Exception.class)
    ResponseEntity<byte[]> protocol(S3Exception e, HttpServletRequest request) {
        return S3ErrorResponder.entity(request, e.code(), e.getMessage());
    }

    @ExceptionHandler(Exception.class)
    ResponseEntity<byte[]> unexpected(Exception e, HttpServletRequest request) {
        log.error("처리하지 못한 오류: {} {}", request.getMethod(), request.getRequestURI(), e);
        return S3ErrorResponder.entity(request, S3ErrorCode.INTERNAL_ERROR, "내부 오류");
    }
}
