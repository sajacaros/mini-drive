package minidrive.objstore.config;

import java.time.Clock;
import java.util.List;
import minidrive.objstore.adapter.in.s3.auth.S3Credentials;
import minidrive.objstore.adapter.in.s3.auth.SigV4AuthenticationFilter;
import minidrive.objstore.adapter.in.s3.auth.SigV4Verifier;
import minidrive.objstore.adapter.in.s3.request.RequestIdFilter;
import minidrive.objstore.adapter.in.s3.request.S3TargetArgumentResolver;
import org.springframework.boot.web.servlet.FilterRegistrationBean;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.core.Ordered;
import org.springframework.web.method.support.HandlerMethodArgumentResolver;
import org.springframework.web.servlet.config.annotation.WebMvcConfigurer;

/** S3 인바운드 어댑터 배선: 요청 id → 서명 검증 순서의 필터, 경로 → 버킷·키 인자. */
@Configuration
class S3WebConfiguration implements WebMvcConfigurer {

    @Bean
    Clock clock() {
        return Clock.systemUTC();
    }

    @Bean
    SigV4Verifier sigV4Verifier(S3Credentials credentials, Clock clock, ObjstoreProperties properties) {
        return new SigV4Verifier(credentials, clock, properties.maxClockSkew());
    }

    @Bean
    FilterRegistrationBean<RequestIdFilter> requestIdFilter() {
        FilterRegistrationBean<RequestIdFilter> registration = new FilterRegistrationBean<>(new RequestIdFilter());
        registration.setOrder(Ordered.HIGHEST_PRECEDENCE);
        return registration;
    }

    @Bean
    FilterRegistrationBean<SigV4AuthenticationFilter> sigV4AuthenticationFilter(SigV4Verifier verifier) {
        FilterRegistrationBean<SigV4AuthenticationFilter> registration =
                new FilterRegistrationBean<>(new SigV4AuthenticationFilter(verifier));
        registration.setOrder(Ordered.HIGHEST_PRECEDENCE + 1);
        return registration;
    }

    @Override
    public void addArgumentResolvers(List<HandlerMethodArgumentResolver> resolvers) {
        resolvers.add(new S3TargetArgumentResolver());
    }
}
