package minidrive.objstore.adapter.in.s3.request;

import jakarta.servlet.http.HttpServletRequest;
import java.util.Collections;
import java.util.Locale;
import java.util.Map;
import java.util.TreeMap;
import minidrive.objstore.domain.object.ObjectMetadata;
import org.springframework.http.HttpHeaders;

/** Content-Type 과 x-amz-meta-* 헤더 ↔ {@link ObjectMetadata}. */
public final class MetadataHeaders {

    private static final String USER_PREFIX = "x-amz-meta-";

    private MetadataHeaders() {
    }

    public static ObjectMetadata from(HttpServletRequest request) {
        Map<String, String> user = new TreeMap<>();
        for (String name : Collections.list(request.getHeaderNames())) {
            String lower = name.toLowerCase(Locale.ROOT);
            if (lower.startsWith(USER_PREFIX)) {
                user.put(lower.substring(USER_PREFIX.length()), request.getHeader(name));
            }
        }
        return new ObjectMetadata(request.getContentType(), user);
    }

    public static void write(ObjectMetadata metadata, HttpHeaders headers) {
        headers.set(HttpHeaders.CONTENT_TYPE, metadata.contentType());
        metadata.userMetadata().forEach((name, value) -> headers.set(USER_PREFIX + name, value));
    }
}
