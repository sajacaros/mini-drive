package minidrive.objstore.application.service;

import java.util.List;
import java.util.Optional;
import minidrive.objstore.application.port.in.ListObjectVersionsUseCase;
import minidrive.objstore.application.port.out.ObjectRepository;
import minidrive.objstore.domain.listing.VersionEntry;
import minidrive.objstore.domain.listing.VersionListing;
import org.springframework.stereotype.Service;
import org.springframework.transaction.annotation.Transactional;

/** ListObjectVersions. 하나 더 읽어 보고 잘렸는지 판단한다. */
@Service
class ListObjectVersionsService implements ListObjectVersionsUseCase {

    private final ObjectRepository objects;
    private final BucketGuard bucketGuard;

    ListObjectVersionsService(ObjectRepository objects, BucketGuard bucketGuard) {
        this.objects = objects;
        this.bucketGuard = bucketGuard;
    }

    @Override
    @Transactional(readOnly = true)
    public VersionListing.Page list(VersionListing.Query query) {
        bucketGuard.require(query.bucket());
        if (query.maxKeys() == 0) {
            return new VersionListing.Page(List.of(), Optional.empty());
        }
        List<VersionEntry> fetched = objects.findVersions(query.bucket(), query.prefix(), query.after(), query.maxKeys() + 1);
        if (fetched.size() <= query.maxKeys()) {
            return new VersionListing.Page(fetched, Optional.empty());
        }
        List<VersionEntry> page = fetched.subList(0, query.maxKeys());
        VersionEntry last = page.getLast();
        return new VersionListing.Page(page,
                Optional.of(new VersionListing.Position(last.key().value(), Optional.of(last.versionId()))));
    }
}
