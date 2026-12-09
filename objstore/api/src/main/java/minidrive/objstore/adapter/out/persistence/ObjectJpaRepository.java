package minidrive.objstore.adapter.out.persistence;

import java.util.List;
import java.util.Optional;
import org.springframework.data.domain.Limit;
import org.springframework.data.jpa.repository.JpaRepository;
import org.springframework.data.jpa.repository.Modifying;
import org.springframework.data.jpa.repository.Query;
import org.springframework.data.repository.query.Param;

/** 키는 COLLATE "C" 라 비교·정렬이 바이트 순서이고, LIKE 'prefix%' 도 인덱스를 탄다. */
interface ObjectJpaRepository extends JpaRepository<ObjectEntity, Long> {

    Optional<ObjectEntity> findByBucketIdAndKeyAndLatestTrue(Long bucketId, String key);

    Optional<ObjectEntity> findByBucketIdAndKeyAndVersionId(Long bucketId, String key, String versionId);

    Optional<ObjectEntity> findFirstByBucketIdAndKeyOrderByIdDesc(Long bucketId, String key);

    @Modifying
    @Query("update ObjectEntity o set o.latest = false where o.bucketId = :bucketId and o.key = :key and o.latest = true")
    int demoteLatest(@Param("bucketId") Long bucketId, @Param("key") String key);

    /** ListObjects: 최신이면서 삭제 표시가 아닌 버전. */
    @Query("""
            select o from ObjectEntity o
            where o.bucketId = :bucketId and o.latest = true and o.deleteMarker = false
              and o.key like :pattern escape '\\' and o.key > :afterKey
            order by o.key""")
    List<ObjectEntity> findPage(@Param("bucketId") Long bucketId,
                                @Param("pattern") String pattern,
                                @Param("afterKey") String afterKey,
                                Limit limit);

    /** ListObjectVersions: afterKey 다음 키부터 모든 버전. */
    @Query("""
            select o from ObjectEntity o
            where o.bucketId = :bucketId and o.key like :pattern escape '\\' and o.key > :afterKey
            order by o.key, o.id desc""")
    List<ObjectEntity> findVersionsAfterKey(@Param("bucketId") Long bucketId,
                                            @Param("pattern") String pattern,
                                            @Param("afterKey") String afterKey,
                                            Limit limit);

    /** ListObjectVersions: (key, 행 id) 다음부터 — 같은 키의 더 오래된 버전, 그다음 키들. */
    @Query("""
            select o from ObjectEntity o
            where o.bucketId = :bucketId and o.key like :pattern escape '\\'
              and (o.key > :afterKey or (o.key = :afterKey and o.id < :afterId))
            order by o.key, o.id desc""")
    List<ObjectEntity> findVersionsAfterVersion(@Param("bucketId") Long bucketId,
                                                @Param("pattern") String pattern,
                                                @Param("afterKey") String afterKey,
                                                @Param("afterId") Long afterId,
                                                Limit limit);

    /**
     * 같은 (버킷, 키) 에 대한 쓰기를 트랜잭션 끝까지 직렬화한다. 아직 행이 없을 때도 잠글 수 있어야 해서
     * 행 잠금 대신 advisory lock 을 쓴다.
     */
    @Query(value = "select count(*) from pg_advisory_xact_lock(:bucketId, hashtext(:key))", nativeQuery = true)
    long lockKey(@Param("bucketId") int bucketId, @Param("key") String key);
}
