package minidrive.objstore.adapter.out.persistence;

import java.util.Optional;
import org.springframework.data.jpa.repository.JpaRepository;

interface BucketJpaRepository extends JpaRepository<BucketEntity, Long> {

    Optional<BucketEntity> findByName(String name);

    boolean existsByName(String name);
}
