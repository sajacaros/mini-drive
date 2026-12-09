package minidrive.objstore.adapter.out.persistence;

import jakarta.persistence.EntityManager;
import java.util.Collection;
import java.util.List;
import java.util.Set;
import java.util.UUID;
import java.util.stream.Collectors;
import minidrive.objstore.application.port.out.BlobReferences;
import minidrive.objstore.domain.object.BlobId;
import org.springframework.stereotype.Component;
import org.springframework.transaction.annotation.Transactional;

/** 객체 세그먼트와 파트 세그먼트를 모두 본다 — 진행 중인 멀티파트의 파트도 살아 있는 데이터다. */
@Component
class BlobReferencesPersistenceAdapter implements BlobReferences {

    private final EntityManager entityManager;

    BlobReferencesPersistenceAdapter(EntityManager entityManager) {
        this.entityManager = entityManager;
    }

    @Override
    @Transactional(readOnly = true)
    public Set<BlobId> findReferenced(Collection<BlobId> ids) {
        if (ids.isEmpty()) {
            return Set.of();
        }
        // UUID 는 그룹과 상관없이 유일하므로 UUID 로 찾고, 주소(그룹 포함)로 돌려준다.
        @SuppressWarnings("unchecked")
        List<Object[]> found = entityManager.createNativeQuery("""
                        select group_id, blob_id from object_segments where blob_id in (:ids)
                        union
                        select group_id, blob_id from part_segments where blob_id in (:ids)""")
                .setParameter("ids", ids.stream().map(BlobId::value).toList())
                .getResultList();
        return found.stream()
                .map(row -> new BlobId(((Number) row[0]).intValue(), (UUID) row[1]))
                .collect(Collectors.toSet());
    }
}
