package minidrive.objstore.domain.listing;

import java.util.List;
import java.util.Optional;
import minidrive.objstore.domain.object.ObjectSummary;

/** 목록 한 페이지. next 가 있으면 잘린(truncated) 것이다. */
public record ListingPage(List<ObjectSummary> objects, List<String> commonPrefixes, Optional<ListingCursor> next) {

    public ListingPage {
        objects = List.copyOf(objects);
        commonPrefixes = List.copyOf(commonPrefixes);
    }

    public boolean truncated() {
        return next.isPresent();
    }

    public int keyCount() {
        return objects.size() + commonPrefixes.size();
    }
}
