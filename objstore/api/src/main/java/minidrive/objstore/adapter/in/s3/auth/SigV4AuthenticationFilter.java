package minidrive.objstore.adapter.in.s3.auth;

import jakarta.servlet.FilterChain;
import jakarta.servlet.ServletException;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import java.io.IOException;
import minidrive.objstore.adapter.in.s3.error.S3ErrorResponder;
import minidrive.objstore.adapter.in.s3.error.S3Exception;
import org.springframework.web.filter.OncePerRequestFilter;

/**
 * 모든 S3 요청의 서명을 확인한다. 익명 요청은 받지 않는다 — 내부 네트워크에서도 게이트웨이 모델
 * (Mini Drive 가 매 요청 인가)을 우회할 수 없게 한다. 헬스체크만 예외다.
 */
public class SigV4AuthenticationFilter extends OncePerRequestFilter {

    private final SigV4Verifier verifier;

    public SigV4AuthenticationFilter(SigV4Verifier verifier) {
        this.verifier = verifier;
    }

    @Override
    protected boolean shouldNotFilter(HttpServletRequest request) {
        return "/health".equals(request.getRequestURI()) && request.getQueryString() == null;
    }

    @Override
    protected void doFilterInternal(HttpServletRequest request, HttpServletResponse response, FilterChain chain)
            throws ServletException, IOException {
        PayloadSignature payload;
        try {
            payload = verifier.verify(request);
        } catch (S3Exception e) {
            S3ErrorResponder.write(request, response, e.code(), e.getMessage());
            return;
        }
        payload.attachTo(request);
        chain.doFilter(request, response);
    }
}
