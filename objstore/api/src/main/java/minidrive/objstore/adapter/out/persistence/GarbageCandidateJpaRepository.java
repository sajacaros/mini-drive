package minidrive.objstore.adapter.out.persistence;

import java.time.Instant;
import java.util.Collection;
import java.util.List;
import java.util.UUID;
import org.springframework.data.domain.Limit;
import org.springframework.data.jpa.repository.JpaRepository;
import org.springframework.data.jpa.repository.Modifying;
import org.springframework.data.jpa.repository.Query;
import org.springframework.data.repository.query.Param;

interface GarbageCandidateJpaRepository extends JpaRepository<GarbageCandidateEntity, UUID> {

    @Query("select c.blobId from GarbageCandidateEntity c where c.blobId in :ids")
    List<UUID> findExistingIds(@Param("ids") Collection<UUID> ids);

    List<GarbageCandidateEntity> findByFirstSeenAtBeforeOrderByFirstSeenAtAsc(Instant seenBefore, Limit limit);

    @Modifying
    @Query("delete from GarbageCandidateEntity c where c.blobId in :ids")
    int deleteByIds(@Param("ids") Collection<UUID> ids);
}
