package minidrive.objstore.adapter.out.persistence;

import jakarta.persistence.LockModeType;
import java.time.Instant;
import java.util.List;
import java.util.Optional;
import org.springframework.data.domain.Limit;
import org.springframework.data.jpa.repository.JpaRepository;
import org.springframework.data.jpa.repository.Lock;
import org.springframework.data.jpa.repository.Modifying;
import org.springframework.data.jpa.repository.Query;
import org.springframework.data.repository.query.Param;

interface MultipartUploadJpaRepository extends JpaRepository<MultipartUploadEntity, Long> {

    Optional<MultipartUploadEntity> findByUploadId(String uploadId);

    @Lock(LockModeType.PESSIMISTIC_WRITE)
    @Query("select u from MultipartUploadEntity u where u.uploadId = :uploadId")
    Optional<MultipartUploadEntity> findLockedByUploadId(@Param("uploadId") String uploadId);

    @Query("select u.uploadId from MultipartUploadEntity u where u.initiatedAt < :before order by u.initiatedAt")
    List<String> findUploadIdsInitiatedBefore(@Param("before") Instant before, Limit limit);

    /** 파트와 파트 세그먼트는 FK ON DELETE CASCADE 로 함께 지워진다. */
    @Modifying
    @Query("delete from MultipartUploadEntity u where u.uploadId = :uploadId")
    int deleteByUploadId(@Param("uploadId") String uploadId);
}
