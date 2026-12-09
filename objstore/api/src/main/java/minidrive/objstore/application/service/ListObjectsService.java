package minidrive.objstore.application.service;

import java.util.List;
import minidrive.objstore.application.port.in.ListObjectsUseCase;
import minidrive.objstore.application.port.out.ObjectRepository;
import minidrive.objstore.domain.listing.ListingBuilder;
import minidrive.objstore.domain.listing.ListingPage;
import minidrive.objstore.domain.listing.ListingQuery;
import minidrive.objstore.domain.object.ObjectSummary;
import org.springframework.stereotype.Service;
import org.springframework.transaction.annotation.Transactional;

/**
 * ListObjectsV2. 키 순서로 묶음씩 읽어 {@link ListingBuilder} 에 흘려 넣는다.
 * 공통 접두어 하나를 만들면 그 접두어 뒤로 건너뛰어 다시 읽는다 — 폴더 안 객체가 많아도 다 읽지 않는다.
 */
@Service
class ListObjectsService implements ListObjectsUseCase {

    private static final int BATCH = 1000;

    private final ObjectRepository objects;
    private final BucketGuard bucketGuard;

    ListObjectsService(ObjectRepository objects, BucketGuard bucketGuard) {
        this.objects = objects;
        this.bucketGuard = bucketGuard;
    }

    @Override
    @Transactional(readOnly = true)
    public ListingPage list(ListingQuery query) {
        bucketGuard.requireExists(query.bucket());
        ListingBuilder builder = new ListingBuilder(query);
        String after = query.cursor().resumeAfter();
        while (!builder.isDone()) {
            List<ObjectSummary> batch = objects.findSummaries(query.bucket(), query.prefix(), after, BATCH);
            if (batch.isEmpty()) {
                break;
            }
            after = feed(builder, batch);
        }
        return builder.build();
    }

    /** 묶음을 흘려 넣고, 다음에 이어 읽을 위치를 돌려준다. */
    private static String feed(ListingBuilder builder, List<ObjectSummary> batch) {
        for (ObjectSummary summary : batch) {
            switch (builder.accept(summary)) {
                case ListingBuilder.Stop() -> {
                    return summary.key().value();
                }
                case ListingBuilder.SkipPast(var cursor) -> {
                    return cursor.resumeAfter();
                }
                case ListingBuilder.Continue() -> {
                }
            }
        }
        return batch.getLast().key().value();
    }
}
