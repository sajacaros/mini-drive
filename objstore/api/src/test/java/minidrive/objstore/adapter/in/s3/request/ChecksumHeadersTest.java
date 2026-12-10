package minidrive.objstore.adapter.in.s3.request;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import minidrive.objstore.adapter.in.s3.error.S3ErrorCode;
import minidrive.objstore.adapter.in.s3.error.S3Exception;
import minidrive.objstore.domain.object.ChecksumAlgorithm;
import org.junit.jupiter.api.Test;
import org.springframework.mock.web.MockHttpServletRequest;

class ChecksumHeadersTest {

    private static MockHttpServletRequest request(String... headers) {
        MockHttpServletRequest request = new MockHttpServletRequest("PUT", "/minidrive/k");
        for (int i = 0; i < headers.length; i += 2) {
            request.addHeader(headers[i], headers[i + 1]);
        }
        return request;
    }

    private static void assertRejected(MockHttpServletRequest request, S3ErrorCode code) {
        assertThatThrownBy(() -> ChecksumHeaders.from(request))
                .isInstanceOfSatisfying(S3Exception.class, e -> assertThat(e.code()).isEqualTo(code));
    }

    @Test
    void 헤더가_없으면_비어_있다() {
        assertThat(ChecksumHeaders.from(request("x-amz-checksum-mode", "ENABLED"))).isEmpty();
    }

    @Test
    void boto3_기본_요청을_읽는다() {
        // botocore 1.36+ 의 평문 HTTP 기본값: CRC32 를 헤더로, 알고리즘 이름을 함께
        var checksum = ChecksumHeaders.from(request("X-Amz-Checksum-Crc32", "yZRlqg==",
                "x-amz-sdk-checksum-algorithm", "CRC32")).orElseThrow();
        assertThat(checksum.algorithm()).isEqualTo(ChecksumAlgorithm.CRC32);
        assertThat(checksum.base64()).isEqualTo("yZRlqg==");
    }

    @Test
    void 형식이_틀리면_InvalidRequest() {
        assertRejected(request("x-amz-checksum-crc32c", "not-base64!"), S3ErrorCode.INVALID_REQUEST);
        assertRejected(request("x-amz-checksum-crc32c", "AAAAAAAA"), S3ErrorCode.INVALID_REQUEST); // 6바이트
        assertRejected(request("x-amz-checksum-crc32c", "AAAAAA==", "x-amz-checksum-sha1", "AAAAAA=="),
                S3ErrorCode.INVALID_REQUEST);
        assertRejected(request("x-amz-sdk-checksum-algorithm", "CRC32"), S3ErrorCode.INVALID_REQUEST);
        assertRejected(request("x-amz-checksum-crc32c", "AAAAAA==", "x-amz-sdk-checksum-algorithm", "CRC32"),
                S3ErrorCode.INVALID_REQUEST);
        assertRejected(request("x-amz-checksum-xxhash3", "AAAAAAAAAAA="), S3ErrorCode.INVALID_REQUEST);
    }

    @Test
    void 끝에_싣는_체크섬은_지원하지_않는다() {
        assertRejected(request("x-amz-trailer", "x-amz-checksum-crc32"), S3ErrorCode.NOT_IMPLEMENTED);
    }
}
