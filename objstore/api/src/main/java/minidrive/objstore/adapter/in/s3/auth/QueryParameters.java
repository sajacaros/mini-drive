package minidrive.objstore.adapter.in.s3.auth;

import java.util.ArrayList;
import java.util.List;
import java.util.Optional;
import minidrive.objstore.adapter.in.s3.request.AwsUriEncoder;

/**
 * 원래 쿼리 문자열을 이름·값 쌍으로(디코딩해서) 푼다. 서블릿의 getParameter 는 쓰지 않는다 — 폼 본문을
 * 읽어 버릴 수 있고 '+' 를 공백으로 바꾸기 때문이다.
 */
record QueryParameters(List<Parameter> parameters) {

    record Parameter(String name, String value) {
    }

    static QueryParameters parse(String rawQuery) {
        List<Parameter> parameters = new ArrayList<>();
        if (rawQuery != null && !rawQuery.isEmpty()) {
            for (String pair : rawQuery.split("&")) {
                if (pair.isEmpty()) {
                    continue;
                }
                int eq = pair.indexOf('=');
                String name = eq < 0 ? pair : pair.substring(0, eq);
                String value = eq < 0 ? "" : pair.substring(eq + 1);
                parameters.add(new Parameter(AwsUriEncoder.decode(name), AwsUriEncoder.decode(value)));
            }
        }
        return new QueryParameters(List.copyOf(parameters));
    }

    Optional<String> first(String name) {
        return parameters.stream().filter(p -> p.name().equals(name)).map(Parameter::value).findFirst();
    }
}
