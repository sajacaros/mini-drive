package minidrive.objstore.application.port.in;

import minidrive.objstore.domain.listing.VersionListing;

public interface ListObjectVersionsUseCase {

    VersionListing.Page list(VersionListing.Query query);
}
