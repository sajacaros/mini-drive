package minidrive.objstore.adapter.in.s3.request;

import java.util.Optional;
import minidrive.objstore.domain.object.VersionId;
import org.springframework.http.HttpHeaders;

/** 버전 관련 요청 인자·응답 헤더. null 버전은 응답 헤더로 내보이지 않는다. */
public final class VersionHeaders {

    public static final String VERSION_ID = "x-amz-version-id";
    public static final String DELETE_MARKER = "x-amz-delete-marker";
    public static final String COPY_SOURCE_VERSION_ID = "x-amz-copy-source-version-id";

    private VersionHeaders() {
    }

    /** 쿼리 인자 versionId. 비었으면 최신을 뜻한다. */
    public static Optional<VersionId> parse(String versionId) {
        return versionId == null || versionId.isEmpty() ? Optional.empty() : Optional.of(new VersionId(versionId));
    }

    public static void put(HttpHeaders headers, String name, VersionId versionId) {
        if (!versionId.isNull()) {
            headers.set(name, versionId.value());
        }
    }
}
