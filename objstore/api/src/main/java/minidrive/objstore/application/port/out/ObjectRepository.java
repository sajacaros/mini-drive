package minidrive.objstore.application.port.out;

import java.util.List;
import java.util.Optional;
import minidrive.objstore.domain.bucket.BucketName;
import minidrive.objstore.domain.listing.VersionEntry;
import minidrive.objstore.domain.listing.VersionListing;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.ObjectSummary;
import minidrive.objstore.domain.object.ObjectVersion;
import minidrive.objstore.domain.object.VersionId;

/** 객체 버전 저장소. 같은 키에 대한 쓰기는 서로 직렬화된다(나중에 커밋한 쪽이 최신). */
public interface ObjectRepository {

    /** 키의 최신 버전(삭제 표시일 수 있다). */
    Optional<ObjectVersion> findLatest(ObjectLocator locator);

    Optional<ObjectVersion> findVersion(ObjectLocator locator, VersionId versionId);

    /**
     * 새 최신 버전으로 넣는다. null 버전이면 같은 키의 기존 null 버전을 대신한다(다른 버전은 남는다).
     * 버킷이 없으면 BUCKET_NOT_FOUND.
     */
    void save(ObjectVersion version);

    /** 그 버전을 영구히 지운다. 최신이었으면 바로 앞 버전이 최신이 된다. 지운 버전을 돌려준다(없었으면 빈 값). */
    Optional<ObjectVersion> deleteVersion(ObjectLocator locator, VersionId versionId);

    /** prefix 로 시작하고 afterKey 보다 큰 키 중, 최신 버전이 삭제 표시가 아닌 것을 바이트 순서로 limit 개까지. */
    List<ObjectSummary> findSummaries(BucketName bucket, String prefix, String afterKey, int limit);

    /** 모든 버전(삭제 표시 포함)을 키 오름차순·같은 키는 최신순으로 after 다음부터 limit 개까지. */
    List<VersionEntry> findVersions(BucketName bucket, String prefix, Optional<VersionListing.Position> after, int limit);
}
