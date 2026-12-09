package minidrive.objstore.adapter.out.persistence;

import java.util.List;
import java.util.Optional;
import org.springframework.data.domain.Limit;
import org.springframework.data.jpa.repository.JpaRepository;
import org.springframework.data.jpa.repository.Modifying;
import org.springframework.data.jpa.repository.Query;
import org.springframework.data.repository.query.Param;

interface ObjectJpaRepository extends JpaRepository<ObjectEntity, Long> {

    Optional<ObjectEntity> findByBucketIdAndKeyAndVersionId(Long bucketId, String key, String versionId);

    /** 키는 COLLATE "C" 라 비교·정렬이 바이트 순서이고, LIKE 'prefix%' 도 인덱스를 탄다. */
    @Query("""
            select o from ObjectEntity o
            where o.bucketId = :bucketId and o.key like :pattern escape '\\' and o.key > :afterKey
            order by o.key""")
    List<ObjectEntity> findPage(@Param("bucketId") Long bucketId,
                                @Param("pattern") String pattern,
                                @Param("afterKey") String afterKey,
                                Limit limit);

    /** 세그먼트는 FK ON DELETE CASCADE 로 함께 지워진다. */
    @Modifying
    @Query("delete from ObjectEntity o where o.bucketId = :bucketId and o.key = :key")
    int deleteByBucketIdAndKey(@Param("bucketId") Long bucketId, @Param("key") String key);

    /**
     * 같은 (버킷, 키) 에 대한 쓰기를 트랜잭션 끝까지 직렬화한다. 아직 행이 없을 때도 잠글 수 있어야 해서
     * 행 잠금 대신 advisory lock 을 쓴다.
     */
    @Query(value = "select count(*) from pg_advisory_xact_lock(:bucketId, hashtext(:key))", nativeQuery = true)
    long lockKey(@Param("bucketId") int bucketId, @Param("key") String key);
}
