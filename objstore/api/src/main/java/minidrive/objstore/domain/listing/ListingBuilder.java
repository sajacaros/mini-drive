package minidrive.objstore.domain.listing;

import java.util.ArrayList;
import java.util.List;
import java.util.Optional;
import minidrive.objstore.domain.object.ObjectSummary;

/**
 * 키 순서로 흘러 들어오는 객체를 한 페이지로 접는다. delimiter 가 있으면 공통 접두어로 묶는다.
 *
 * <p>S3 규칙대로 객체와 공통 접두어를 합쳐 maxKeys 개까지 담는다. 다 찬 뒤 하나가 더 들어오면 그
 * 페이지는 잘린 것이고, 마지막으로 담은 것 뒤가 다음 커서가 된다.
 */
public final class ListingBuilder {

    /** 받은 객체를 어떻게 했는지. SkipPast 면 그 접두어로 시작하는 키는 더 보낼 필요가 없다. */
    public sealed interface Decision {
    }

    public record Continue() implements Decision {
    }

    public record SkipPast(ListingCursor cursor) implements Decision {
    }

    public record Stop() implements Decision {
    }

    private final ListingQuery query;
    private final List<ObjectSummary> objects = new ArrayList<>();
    private final List<String> commonPrefixes = new ArrayList<>();
    private ListingCursor last;
    private boolean truncated;

    public ListingBuilder(ListingQuery query) {
        this.query = query;
        this.last = query.cursor();
    }

    public Decision accept(ObjectSummary summary) {
        String key = summary.key().value();
        Optional<String> commonPrefix = commonPrefixOf(key);
        if (commonPrefix.isPresent() && commonPrefix.get().equals(lastCommonPrefix())) {
            return new SkipPast(last);
        }
        if (isFull()) {
            truncated = true;
            return new Stop();
        }
        if (commonPrefix.isPresent()) {
            commonPrefixes.add(commonPrefix.get());
            last = new ListingCursor.AfterPrefix(commonPrefix.get());
            return new SkipPast(last);
        }
        objects.add(summary);
        last = new ListingCursor.AfterKey(key);
        return new Continue();
    }

    public boolean isDone() {
        return truncated;
    }

    public ListingPage build() {
        return new ListingPage(objects, commonPrefixes, truncated ? Optional.of(last) : Optional.empty());
    }

    private boolean isFull() {
        return objects.size() + commonPrefixes.size() >= query.maxKeys();
    }

    private String lastCommonPrefix() {
        return last instanceof ListingCursor.AfterPrefix(String prefix) ? prefix : null;
    }

    private Optional<String> commonPrefixOf(String key) {
        if (query.delimiter().isEmpty() || !key.startsWith(query.prefix())) {
            return Optional.empty();
        }
        String delimiter = query.delimiter().get();
        int at = key.indexOf(delimiter, query.prefix().length());
        return at < 0 ? Optional.empty() : Optional.of(key.substring(0, at + delimiter.length()));
    }
}
