package minidrive.objstore.domain;

import static org.assertj.core.api.Assertions.assertThat;

import java.nio.charset.StandardCharsets;
import java.util.List;
import minidrive.objstore.domain.object.ETag;
import org.junit.jupiter.api.Test;

class ETagTest {

    @Test
    void 단일_업로드는_본문_MD5다() {
        ETag etag = ETag.fromMd5(ETag.newMd5().digest("hello".getBytes(StandardCharsets.UTF_8)));
        assertThat(etag.value()).isEqualTo("5d41402abc4b2a76b9719d911017c592");
        assertThat(etag.quoted()).isEqualTo("\"5d41402abc4b2a76b9719d911017c592\"");
    }

    @Test
    void 멀티파트는_파트_MD5를_이어_붙인_것의_MD5에_파트_수를_붙인다() {
        // S3 와 같은 규칙: md5(md5("a") || md5("b")) + "-2"
        ETag a = ETag.fromMd5(ETag.newMd5().digest("a".getBytes(StandardCharsets.UTF_8)));
        ETag b = ETag.fromMd5(ETag.newMd5().digest("b".getBytes(StandardCharsets.UTF_8)));
        var md5 = ETag.newMd5();
        md5.update(ETag.newMd5().digest("a".getBytes(StandardCharsets.UTF_8)));
        md5.update(ETag.newMd5().digest("b".getBytes(StandardCharsets.UTF_8)));
        String expected = ETag.fromMd5(md5.digest()).value() + "-2";
        assertThat(ETag.ofMultipart(List.of(a, b)).value()).isEqualTo(expected);
    }

    @Test
    void 따옴표가_있든_없든_같은_값으로_읽는다() {
        assertThat(ETag.parse("\"abc\"")).isEqualTo(ETag.parse("abc"));
    }
}
