package minidrive.objstore.adapter.in.s3.error;

import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import java.io.IOException;
import minidrive.objstore.adapter.in.s3.request.RequestIdFilter;
import minidrive.objstore.adapter.in.s3.xml.S3XmlResponses;
import org.springframework.http.HttpHeaders;
import org.springframework.http.MediaType;
import org.springframework.http.ResponseEntity;

/** S3 오류 응답(XML) 을 만든다. 컨트롤러 밖(필터)과 안(예외 처리기)이 같은 모양을 쓰게 한다. */
public final class S3ErrorResponder {

    private S3ErrorResponder() {
    }

    public static ResponseEntity<byte[]> entity(HttpServletRequest request, S3ErrorCode code, String message) {
        return entity(request, code, message, HttpHeaders.EMPTY);
    }

    public static ResponseEntity<byte[]> entity(HttpServletRequest request, S3ErrorCode code, String message,
                                                HttpHeaders headers) {
        if (isHead(request)) {
            return ResponseEntity.status(code.status()).headers(headers).build(); // HEAD 응답에는 본문이 없다
        }
        return ResponseEntity.status(code.status())
                .headers(headers)
                .contentType(MediaType.APPLICATION_XML)
                .body(body(request, code, message));
    }

    public static void write(HttpServletRequest request, HttpServletResponse response, S3ErrorCode code,
                             String message) throws IOException {
        response.setStatus(code.status().value());
        if (isHead(request)) {
            return;
        }
        byte[] body = body(request, code, message);
        response.setHeader(HttpHeaders.CONTENT_TYPE, MediaType.APPLICATION_XML_VALUE);
        response.setContentLength(body.length);
        response.getOutputStream().write(body);
    }

    private static byte[] body(HttpServletRequest request, S3ErrorCode code, String message) {
        return S3XmlResponses.error(code.code(), message, request.getRequestURI(), RequestIdFilter.requestId(request));
    }

    private static boolean isHead(HttpServletRequest request) {
        return "HEAD".equals(request.getMethod());
    }
}
