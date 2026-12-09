package minidrive.objstore.adapter.in.s3.controller;

import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.util.Arrays;
import minidrive.objstore.adapter.in.s3.error.S3ErrorCode;
import minidrive.objstore.adapter.in.s3.error.S3Exception;
import minidrive.objstore.adapter.in.s3.request.MetadataHeaders;
import minidrive.objstore.adapter.in.s3.request.VersionHeaders;
import minidrive.objstore.adapter.in.s3.xml.S3Time;
import minidrive.objstore.application.port.in.ObjectUseCase;
import minidrive.objstore.domain.object.ByteRange;
import minidrive.objstore.domain.object.ETag;
import minidrive.objstore.domain.object.ResolvedRange;
import minidrive.objstore.domain.object.StoredObject;
import org.springframework.http.HttpHeaders;
import org.springframework.http.HttpStatus;

/**
 * GetObject·HeadObject 응답. 조건부 요청(If-Match·If-None-Match·If-Range)과 Range 를 처리하고 본문을
 * 스트리밍한다. 동영상 탐색(Range)과 브라우저 캐시 재검증(If-None-Match)이 nginx 를 거쳐 들어온다.
 */
final class ObjectDownload {

    private final ObjectUseCase objects;
    private final StoredObject object;
    private final HttpServletRequest request;
    private final HttpServletResponse response;

    ObjectDownload(ObjectUseCase objects, StoredObject object, HttpServletRequest request, HttpServletResponse response) {
        this.objects = objects;
        this.object = object;
        this.request = request;
        this.response = response;
    }

    void send(boolean withBody) throws IOException {
        String ifMatch = request.getHeader(HttpHeaders.IF_MATCH);
        if (ifMatch != null && !matches(ifMatch)) {
            throw new S3Exception(S3ErrorCode.PRECONDITION_FAILED, "If-Match 조건이 맞지 않는다");
        }
        String ifNoneMatch = request.getHeader(HttpHeaders.IF_NONE_MATCH);
        if (ifNoneMatch != null && matches(ifNoneMatch)) {
            writeObjectHeaders();
            response.setStatus(HttpStatus.NOT_MODIFIED.value());
            return;
        }
        ResolvedRange range = requestedRange();
        // 본문을 헤더보다 먼저 연다. 저장소가 실패하면 아직 아무 헤더도 쓰지 않았으니 깔끔한 오류(503)로 답할 수 있다.
        // 200 을 보낸 뒤 실패하면 클라이언트는 잘린 응답만 받는다(E2E 에서 확인).
        InputStream content = withBody ? objects.openContent(object, range) : null;
        writeObjectHeaders();
        response.setContentLengthLong(range.length());
        if (range.isWhole()) {
            response.setStatus(HttpStatus.OK.value());
        } else {
            response.setStatus(HttpStatus.PARTIAL_CONTENT.value());
            response.setHeader(HttpHeaders.CONTENT_RANGE,
                    "bytes %d-%d/%d".formatted(range.start(), range.endExclusive() - 1, range.totalSize()));
        }
        if (content != null) {
            try (content; OutputStream out = response.getOutputStream()) {
                content.transferTo(out);
            }
        }
    }

    private void writeObjectHeaders() {
        HttpHeaders headers = new HttpHeaders();
        MetadataHeaders.write(object.metadata(), headers);
        headers.forEach((name, values) -> values.forEach(value -> response.addHeader(name, value)));
        response.setHeader(HttpHeaders.ETAG, object.etag().quoted());
        response.setHeader(HttpHeaders.LAST_MODIFIED, S3Time.http(object.lastModified()));
        response.setHeader(HttpHeaders.ACCEPT_RANGES, "bytes");
        if (!object.versionId().isNull()) {
            response.setHeader(VersionHeaders.VERSION_ID, object.versionId().value());
        }
    }

    /** Range 가 있고, If-Range 가 없거나 현재 ETag 와 같을 때만 범위를 적용한다. */
    private ResolvedRange requestedRange() {
        String ifRange = request.getHeader(HttpHeaders.IF_RANGE);
        if (ifRange != null && !ETag.parse(ifRange).equals(object.etag())) {
            return ResolvedRange.whole(object.size());
        }
        return ByteRange.parse(request.getHeader(HttpHeaders.RANGE))
                .map(range -> range.resolve(object.size()))
                .orElse(ResolvedRange.whole(object.size()));
    }

    /** "*" 이거나, 쉼표로 나열된 ETag(약한 ETag 표기 W/ 포함) 중 하나가 현재 ETag 와 같은지. */
    private boolean matches(String header) {
        return Arrays.stream(header.split(","))
                .map(String::strip)
                .anyMatch(candidate -> candidate.equals("*")
                        || ETag.parse(candidate.startsWith("W/") ? candidate.substring(2) : candidate).equals(object.etag()));
    }
}
