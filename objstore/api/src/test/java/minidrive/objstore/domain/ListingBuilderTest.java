package minidrive.objstore.domain;

import static org.assertj.core.api.Assertions.assertThat;

import java.time.Instant;
import java.util.ArrayList;
import java.util.List;
import java.util.Optional;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.listing.ListingBuilder;
import minidrive.objstore.domain.listing.ListingCursor;
import minidrive.objstore.domain.listing.ListingPage;
import minidrive.objstore.domain.listing.ListingQuery;
import minidrive.objstore.domain.object.ETag;
import minidrive.objstore.domain.object.ObjectKey;
import minidrive.objstore.domain.object.ObjectSummary;
import org.junit.jupiter.api.Test;

/** 저장소 대신 정렬된 키 목록으로 ListObjectsService 의 읽기 루프를 흉내 낸다. */
class ListingBuilderTest {

    private static final List<String> KEYS = List.of(
            "a.txt", "docs/1", "docs/2", "docs/sub/3", "img/x", "z.txt");

    private static ListingPage list(String prefix, String delimiter, ListingCursor cursor, int maxKeys) {
        ListingQuery query = new ListingQuery(new BucketName("bucket"), prefix, Optional.ofNullable(delimiter), cursor, maxKeys);
        ListingBuilder builder = new ListingBuilder(query);
        String after = cursor.resumeAfter();
        for (String key : KEYS) {
            if (builder.isDone()) {
                break;
            }
            if (key.compareTo(after) <= 0 || !key.startsWith(query.prefix())) {
                continue;
            }
            if (builder.accept(new ObjectSummary(new ObjectKey(key), 1, new ETag("e"), Instant.EPOCH))
                    instanceof ListingBuilder.SkipPast(var skip)) {
                after = skip.resumeAfter();
            }
        }
        return builder.build();
    }

    private static List<String> keys(ListingPage page) {
        return page.objects().stream().map(o -> o.key().value()).toList();
    }

    @Test
    void 구분자가_없으면_모든_키를_평평하게() {
        assertThat(keys(list("", null, ListingCursor.START, 1000))).isEqualTo(KEYS);
    }

    @Test
    void 구분자가_있으면_폴더를_공통_접두어로_묶는다() {
        ListingPage page = list("", "/", ListingCursor.START, 1000);
        assertThat(keys(page)).containsExactly("a.txt", "z.txt");
        assertThat(page.commonPrefixes()).containsExactly("docs/", "img/");
        assertThat(page.truncated()).isFalse();
    }

    @Test
    void 접두어_안에서_한_단계만() {
        ListingPage page = list("docs/", "/", ListingCursor.START, 1000);
        assertThat(keys(page)).containsExactly("docs/1", "docs/2");
        assertThat(page.commonPrefixes()).containsExactly("docs/sub/");
    }

    @Test
    void 페이지를_이어_읽으면_빠짐도_겹침도_없다() {
        List<String> seen = new ArrayList<>();
        ListingCursor cursor = ListingCursor.START;
        int pages = 0;
        while (true) {
            ListingPage page = list("", "/", cursor, 1);
            seen.addAll(keys(page));
            seen.addAll(page.commonPrefixes());
            pages++;
            if (!page.truncated()) {
                break;
            }
            cursor = ListingCursor.fromToken(page.next().orElseThrow().toToken());
        }
        assertThat(seen).containsExactly("a.txt", "docs/", "img/", "z.txt");
        assertThat(pages).isEqualTo(4);
    }

    @Test
    void v1_marker_로_이어_읽어도_공통_접두어가_다시_나오지_않는다() {
        List<String> seen = new ArrayList<>();
        ListingCursor cursor = ListingCursor.START;
        while (true) {
            ListingPage page = list("", "/", cursor, 1);
            seen.addAll(keys(page));
            seen.addAll(page.commonPrefixes());
            if (!page.truncated()) {
                break;
            }
            // 클라이언트는 NextMarker(평문)만 들고 온다
            cursor = ListingCursor.fromMarker(page.next().orElseThrow().position(), "", Optional.of("/"));
        }
        assertThat(seen).containsExactly("a.txt", "docs/", "img/", "z.txt");
    }
}
