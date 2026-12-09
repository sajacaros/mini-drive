package minidrive.objstore.adapter.in.s3.auth;

import jakarta.servlet.http.HttpServletRequest;
import java.util.Collections;
import java.util.Comparator;
import java.util.List;
import java.util.stream.Collectors;
import minidrive.objstore.adapter.in.s3.request.AwsUriEncoder;

/**
 * SigV4 정규 요청(canonical request). 클라이언트가 서명할 때 만든 것과 바이트 단위로 같아야 한다.
 *
 * <pre>
 * METHOD \n 정규URI \n 정규쿼리 \n 정규헤더들 \n \n 서명헤더목록 \n 본문해시
 * </pre>
 *
 * <p>경로는 받은 그대로 쓰지 않고 한 번 디코딩한 뒤 AWS 규칙으로 다시 인코딩한다. nginx 가 presigned
 * 요청을 넘길 때 경로를 디코딩된 형태로 보내도 클라이언트가 서명한 형태와 같아지게 하려는 것이다.
 */
final class CanonicalRequest {

    private CanonicalRequest() {
    }

    static String of(HttpServletRequest request, SigV4Authorization authorization) {
        String path = request.getRequestURI().substring(request.getContextPath().length());
        return String.join("\n",
                request.getMethod(),
                AwsUriEncoder.encode(AwsUriEncoder.decode(path), false),
                canonicalQuery(QueryParameters.parse(request.getQueryString()), authorization.presigned()),
                canonicalHeaders(request, authorization.signedHeaders()),
                String.join(";", authorization.signedHeaders()),
                authorization.payloadHash());
    }

    private static String canonicalQuery(QueryParameters query, boolean presigned) {
        return query.parameters().stream()
                .filter(p -> !(presigned && p.name().equals(SigV4Authorization.SIGNATURE_PARAMETER)))
                .map(p -> new QueryParameters.Parameter(AwsUriEncoder.encode(p.name(), true), AwsUriEncoder.encode(p.value(), true)))
                .sorted(Comparator.comparing(QueryParameters.Parameter::name).thenComparing(QueryParameters.Parameter::value))
                .map(p -> p.name() + "=" + p.value())
                .collect(Collectors.joining("&"));
    }

    /** 각 줄 "이름:값\n". 끝의 빈 줄은 String.join 이 만드는 구분자와 합쳐져 규격의 "\n\n" 이 된다. */
    private static String canonicalHeaders(HttpServletRequest request, List<String> signedHeaders) {
        StringBuilder out = new StringBuilder();
        for (String name : signedHeaders) {
            List<String> values = Collections.list(request.getHeaders(name));
            String joined = values.stream()
                    .map(v -> v.strip().replaceAll("\\s+", " "))
                    .collect(Collectors.joining(","));
            out.append(name).append(':').append(joined).append('\n');
        }
        return out.toString();
    }
}
