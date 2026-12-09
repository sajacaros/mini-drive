package minidrive.objstore.adapter.in.s3.request;

import jakarta.servlet.http.HttpServletRequest;
import java.util.Set;

/** 버킷에 붙는 S3 하위 리소스 쿼리(?acl, ?location …). 이 서버는 하나도 지원하지 않는다. */
public final class BucketSubresources {

    private static final Set<String> NAMES = Set.of(
            "acl", "accelerate", "analytics", "cors", "encryption", "intelligent-tiering", "inventory",
            "lifecycle", "location", "logging", "metrics", "notification", "object-lock", "ownershipControls",
            "policy", "policyStatus", "publicAccessBlock", "replication", "requestPayment", "tagging",
            "uploads", "versioning", "versions", "website");

    private BucketSubresources() {
    }

    public static boolean isPresent(HttpServletRequest request) {
        return request.getParameterMap().keySet().stream().anyMatch(NAMES::contains);
    }
}
