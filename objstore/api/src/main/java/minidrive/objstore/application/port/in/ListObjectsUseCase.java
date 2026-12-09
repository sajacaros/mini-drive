package minidrive.objstore.application.port.in;

import minidrive.objstore.domain.listing.ListingPage;
import minidrive.objstore.domain.listing.ListingQuery;

public interface ListObjectsUseCase {

    ListingPage list(ListingQuery query);
}
