package minidrive.objstore.domain.bucket;

import java.util.regex.Pattern;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;

/**
 * 버킷 이름. S3 규칙 중 경로 방식 접근에 필요한 것만 지킨다:
 * 3~63자, 소문자·숫자·점·하이픈, 처음과 끝은 소문자나 숫자.
 */
public record BucketName(String value) {

    private static final Pattern RULE = Pattern.compile("[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]");

    public BucketName {
        if (value == null || !RULE.matcher(value).matches() || value.contains("..")) {
            throw new ObjstoreException(ErrorType.INVALID_BUCKET_NAME, "버킷 이름이 규칙에 맞지 않는다: " + value);
        }
    }

    @Override
    public String toString() {
        return value;
    }
}
