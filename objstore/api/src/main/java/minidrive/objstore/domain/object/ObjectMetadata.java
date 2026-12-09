package minidrive.objstore.domain.object;

import java.util.Map;
import java.util.TreeMap;

/** 객체를 설명하는 속성. userMetadata 는 x-amz-meta-* 의 이름(소문자, 접두어 제외)과 값이다. */
public record ObjectMetadata(String contentType, Map<String, String> userMetadata) {

    public static final String DEFAULT_CONTENT_TYPE = "binary/octet-stream";

    public ObjectMetadata {
        contentType = (contentType == null || contentType.isBlank()) ? DEFAULT_CONTENT_TYPE : contentType;
        userMetadata = userMetadata == null ? Map.of() : Map.copyOf(new TreeMap<>(userMetadata));
    }
}
