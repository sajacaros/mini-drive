package minidrive.objstore.adapter.in.s3.request;

import jakarta.servlet.http.HttpServletRequest;

/**
 * 경로 방식 주소 /{bucket}/{key...} 를 버킷과 키로 나눈다. 키에는 '/' 가 들어갈 수 있으므로
 * 원래 요청 URI 에서 첫 '/' 만 기준으로 자르고 각각 디코딩한다.
 */
public record S3Path(String bucket, String key) {

    public static S3Path of(HttpServletRequest request) {
        String path = request.getRequestURI().substring(request.getContextPath().length());
        String withoutLeadingSlash = path.startsWith("/") ? path.substring(1) : path;
        int slash = withoutLeadingSlash.indexOf('/');
        if (slash < 0) {
            return new S3Path(AwsUriEncoder.decode(withoutLeadingSlash), "");
        }
        return new S3Path(
                AwsUriEncoder.decode(withoutLeadingSlash.substring(0, slash)),
                AwsUriEncoder.decode(withoutLeadingSlash.substring(slash + 1)));
    }
}
