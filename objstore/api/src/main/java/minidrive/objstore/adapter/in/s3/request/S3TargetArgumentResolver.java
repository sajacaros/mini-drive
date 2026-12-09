package minidrive.objstore.adapter.in.s3.request;

import jakarta.servlet.http.HttpServletRequest;
import minidrive.objstore.adapter.in.s3.error.S3ErrorCode;
import minidrive.objstore.adapter.in.s3.error.S3Exception;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.object.ObjectLocator;
import org.springframework.core.MethodParameter;
import org.springframework.web.bind.support.WebDataBinderFactory;
import org.springframework.web.context.request.NativeWebRequest;
import org.springframework.web.method.support.HandlerMethodArgumentResolver;
import org.springframework.web.method.support.ModelAndViewContainer;

/**
 * 컨트롤러 인자 {@link BucketName}·{@link ObjectLocator} 를 요청 경로에서 만든다.
 * 키가 비었는데 객체 동작으로 들어왔다면, 이 서버가 지원하지 않는 버킷 수준 동작이다(ListObjects v1 등).
 */
public class S3TargetArgumentResolver implements HandlerMethodArgumentResolver {

    @Override
    public boolean supportsParameter(MethodParameter parameter) {
        Class<?> type = parameter.getParameterType();
        return type == BucketName.class || type == ObjectLocator.class;
    }

    @Override
    public Object resolveArgument(MethodParameter parameter, ModelAndViewContainer mavContainer,
                                  NativeWebRequest webRequest, WebDataBinderFactory binderFactory) {
        S3Path path = S3Path.of(webRequest.getNativeRequest(HttpServletRequest.class));
        if (parameter.getParameterType() == BucketName.class) {
            return new BucketName(path.bucket());
        }
        if (path.key().isEmpty()) {
            throw new S3Exception(S3ErrorCode.NOT_IMPLEMENTED, "지원하지 않는 버킷 수준 요청이다");
        }
        return ObjectLocator.of(path.bucket(), path.key());
    }
}
