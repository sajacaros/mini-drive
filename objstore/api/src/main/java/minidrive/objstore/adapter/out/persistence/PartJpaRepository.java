package minidrive.objstore.adapter.out.persistence;

import java.util.List;
import java.util.Optional;
import org.springframework.data.domain.Limit;
import org.springframework.data.jpa.repository.JpaRepository;

interface PartJpaRepository extends JpaRepository<PartEntity, Long> {

    Optional<PartEntity> findByUploadPkAndPartNumber(Long uploadPk, int partNumber);

    List<PartEntity> findByUploadPkAndPartNumberGreaterThanOrderByPartNumberAsc(Long uploadPk, int partNumber, Limit limit);
}
