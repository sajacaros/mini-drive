package minidrive.objstore.adapter.out.cluster;

import java.io.InputStream;
import java.time.Clock;
import java.time.Instant;
import java.util.ArrayList;
import java.util.List;
import java.util.Optional;
import java.util.TreeMap;
import java.util.UUID;
import minidrive.objstore.adapter.out.cluster.ClusterMap.GroupView;
import minidrive.objstore.adapter.out.cluster.ClusterMap.MemberView;
import minidrive.objstore.application.port.out.BlobStore;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.object.BlobId;
import minidrive.objstore.domain.object.Segment;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

/**
 * 교재의 "데이터 라우팅 서비스"(spec/objstore-design.md 6.3절). 배치 서비스가 정한 그룹의 주 노드에 쓰고,
 * 읽기는 그룹의 동기화된 구성원 중 하나에서 하되 실패하면 다음 구성원으로 넘어간다. 소거 코드 그룹이면 구성원
 * 목록(조각 순서)을 함께 보내 받은 노드가 조각을 모으게 한다 — 인코딩·복원은 데이터 노드가 한다(10.9절).
 *
 * <p>쓰기는 다시 시도하지 않는다 — 클라이언트 본문이 스트림이라 되감을 수 없다. 실패는 503 으로 돌려주고
 * S3 클라이언트의 재시도에 맡긴다(boto3 기본 3회). 다음 시도는 배치 서비스가 다른 그룹을 줄 수 있다.
 */
class ClusterBlobStore implements BlobStore {

    private static final Logger log = LoggerFactory.getLogger(ClusterBlobStore.class);

    private final PlacementClient placement;
    private final ClusterMapCache map;
    private final DataNodeClient nodes;
    private final SuspectReporter suspects;

    /** 테스트용: 의심 보고를 부른 스레드에서 바로 보낸다. */
    ClusterBlobStore(PlacementClient placement, ClusterMapCache map, DataNodeClient nodes) {
        this(placement, map, nodes, new SuspectReporter(placement, map, Runnable::run, Clock.systemUTC(),
                SuspectReporter.DEFAULT_COOLDOWN));
    }

    ClusterBlobStore(PlacementClient placement, ClusterMapCache map, DataNodeClient nodes, SuspectReporter suspects) {
        this.placement = placement;
        this.map = map;
        this.nodes = nodes;
        this.suspects = suspects;
    }

    @Override
    public PutResult put(InputStream content, long length) {
        PlacementClient.Assignment target;
        try {
            target = placement.assign(length);
        } catch (NodeUnavailableException e) {
            map.refresh();
            throw unavailable("blob 저장 실패: " + e.getMessage(), e);
        }
        try {
            return nodes.putPrimary(target, content, length);
        } catch (NodeUnavailableException e) {
            if (!e.failedNodes().isEmpty()) {
                // 다음 쓰기부터 그 그룹을 잠깐 피한다(그룹 쉼) — 노드 의심은 배치 서비스가 확인한 뒤에만(spec 8.2절)
                placement.reportWriteFailure(target.group(), e.failedNodes());
            }
            map.refresh();
            throw unavailable("blob 저장 실패: " + e.getMessage(), e);
        }
    }

    /**
     * 동기화된 구성원을 차례로 시도한다. 닿지 못한 구성원(연결 실패 — HTTP 로 실패를 답한 노드는 살아 있으므로 빼고)과
     * 소거 코드 코디네이터가 알려 준 닿지 못한 조각 노드는 배치 서비스에 알린다(비동기, spec 8.2절). 읽기가 성공해도 알린다 —
     * 이 요청은 버텼지만 다음 요청들이 같은 노드에 연결 제한(2초)을 기다리지 않게.
     */
    @Override
    public InputStream open(Segment segment) {
        GroupView group = groupOf(segment.blobId().group());
        NodeUnavailableException last = null;
        List<String> unreachable = new ArrayList<>();
        for (MemberView member : group.readable()) {
            try {
                // 이 요청에서 이미 닿지 못한 구성원의 조각은 코디네이터에 힌트로 준다 — 맵이 아직 모르는 동안에도
                // 코디네이터가 그 노드들에 조각마다 연결 제한을 기다리지 않게(E2E: 8+4 조각 넷 손실 첫 요청 42초)
                DataNodeClient.Opened opened = nodes.open(member.url(), segment,
                        group.shardRoute().map(route -> route.withUnreachable(unreachable)));
                unreachable.addAll(opened.unreachable());
                if (!unreachable.isEmpty()) {
                    suspects.report(unreachable);
                }
                return opened.body();
            } catch (NodeUnavailableException e) {
                last = e;
                if (e.status() == 0) {
                    unreachable.add(member.url()); // 닿지 못했다. 503 등은 노드가 살아서 답한 것
                }
                if (e.corrupt()) {
                    // 교재 그림 19: 체크섬이 다르면 다른 장애 도메인에서 다시 읽는다. 그 노드는 손상을 표시하고 스스로 고친다
                    // (데이터 노드 Healer). 노드는 살아 있으므로 의심으로 알리지 않는다. 소거 코드면 그 노드가 코디네이터로서
                    // 자기 조각이 손상 표시된 경우다 — 다른 구성원이 코디네이터가 되면 그 조각 없이 복원한다
                    log.warn("구성원 {} 의 사본이 손상됐다 — 다음 구성원에서 읽는다: {}", member.nodeId(), e.getMessage());
                    continue;
                }
                if (group.erasure() && e.status() == 503) {
                    // 닿는 코디네이터가 조각을 모을 수 없다고 답했다 — 다른 구성원도 같은 조각들을 보므로 더 물어봐야 소용없다
                    log.warn("소거 코드 그룹 {} 의 조각을 모을 수 없다: {}", group.id(), e.getMessage());
                    break;
                }
                log.warn("구성원 {} 에서 읽지 못해 다음 구성원으로 넘어간다: {}", member.nodeId(), e.getMessage());
            }
        }
        if (!unreachable.isEmpty()) {
            suspects.report(unreachable);
        }
        map.refresh();
        throw unavailable("그룹 %d 의 어느 구성원에서도 blob %s 을 읽을 수 없다".formatted(group.id(), segment.blobId()), last);
    }

    /** 모든 구성원에 삭제 표시를 보낸다(최선 노력). 닿지 못한 구성원의 사본은 그 노드의 쓰레기로 남는다. */
    @Override
    public void delete(BlobId id) {
        map.current().group(id.group()).ifPresent(group -> group.members().forEach(member -> {
            try {
                nodes.delete(member.url(), id);
            } catch (NodeUnavailableException e) {
                log.warn("구성원 {} 에 삭제를 전하지 못했다: {}", member.nodeId(), e.getMessage());
            }
        }));
    }

    @Override
    public boolean isAvailable() {
        return map.refresh().hasWritableGroup();
    }

    /**
     * 그룹 id 순, 그룹 안에서는 UUID 순. 그룹마다 동기화된 구성원 <b>모두</b>의 목록을 합친다 — 잠깐 내려갔던
     * 구성원은 그동안의 삭제를 놓쳐 남들에게 없는 사본을 갖고 있을 수 있고, 쓰레기 수집이 그것까지 찾아 지우게
     * 하려는 것이다(삭제는 모든 구성원에 간다). 닿지 않는 구성원은 건너뛰되, 하나도 닿지 않으면 실패한다.
     */
    @Override
    public List<StoredBlob> list(Optional<BlobId> after, Instant createdBefore, int limit) {
        List<StoredBlob> out = new ArrayList<>();
        int fromGroup = after.map(BlobId::group).orElse(1);
        for (GroupView group : map.current().groupsFrom(fromGroup).toList()) {
            String afterUuid = after.filter(a -> a.group() == group.id()).map(BlobId::toString).orElse("");
            for (DataNodeClient.Listed blob : unionOfMembers(group, afterUuid, createdBefore, limit - out.size())) {
                out.add(new StoredBlob(new BlobId(group.id(), UUID.fromString(blob.blobId())), blob.size(),
                        Instant.ofEpochMilli(blob.createdAt())));
            }
            if (out.size() >= limit) {
                break;
            }
        }
        return out;
    }

    /** 구성원마다 같은 위치부터 limit 개씩 받아 UUID 순으로 합치고 앞의 limit 개만 남긴다. */
    private List<DataNodeClient.Listed> unionOfMembers(GroupView group, String afterUuid, Instant createdBefore, int limit) {
        TreeMap<String, DataNodeClient.Listed> merged = new TreeMap<>();
        boolean anyReached = false;
        for (MemberView member : group.readable()) {
            try {
                nodes.list(member.url(), group.id(), afterUuid, createdBefore, limit)
                        .forEach(blob -> merged.putIfAbsent(blob.blobId(), blob));
                anyReached = true;
            } catch (NodeUnavailableException e) {
                log.warn("구성원 {} 의 목록을 받지 못해 건너뛴다: {}", member.nodeId(), e.getMessage());
            }
        }
        if (!anyReached) {
            throw unavailable("그룹 %d 의 어느 구성원에서도 목록을 받지 못했다".formatted(group.id()), null);
        }
        return merged.values().stream().limit(limit).toList();
    }

    private GroupView groupOf(int id) {
        return map.current().group(id)
                .or(() -> map.refresh().group(id))
                .orElseThrow(() -> unavailable("클러스터 맵에 그룹 " + id + " 이 없다", null));
    }

    private static ObjstoreException unavailable(String message, Throwable cause) {
        return new ObjstoreException(ErrorType.STORAGE_UNAVAILABLE, message, cause);
    }
}
