package minidrive.objstore.adapter.out.cluster;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import java.io.ByteArrayInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.util.ArrayList;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import java.util.UUID;
import minidrive.objstore.adapter.out.cluster.ClusterMap.GroupView;
import minidrive.objstore.adapter.out.cluster.ClusterMap.MemberView;
import minidrive.objstore.application.port.out.BlobStore;
import minidrive.objstore.application.port.out.BlobStore.StoredBlob;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.object.BlobId;
import minidrive.objstore.domain.object.Segment;
import org.junit.jupiter.api.Test;

/** 데이터 라우팅 규칙: 구성원 넘김, 동기화 중 구성원 제외, 그룹을 넘는 목록, 최선 노력 삭제. HTTP 없이. */
class ClusterBlobStoreTest {

    private static MemberView member(String id, String state, boolean up) {
        return new MemberView(id, "http://" + id, state, up, false);
    }

    private final ClusterMap clusterMap = new ClusterMap(List.of(
            new GroupView(1, "replica", 0, 0, false, List.of(member("a", "in_sync", false), member("b", "syncing", true),
                    member("c", "in_sync", true))),
            new GroupView(2, "replica", 0, 0, true, List.of(member("c", "in_sync", true), member("d", "in_sync", true),
                    member("e", "in_sync", true)))));

    private final PlacementClient placement = new PlacementClient(null) {
        @Override
        ClusterMap fetchMap() {
            mapFetches++;
            return clusterMap;
        }

        @Override
        Assignment assign(long size) {
            assignedSizes.add(size);
            return new Assignment(2, "replica", 0, 0, "http://c", List.of("http://d", "http://e"), List.of());
        }

        @Override
        void suspect(List<String> nodeUrls) {
            suspected.addAll(nodeUrls);
        }

        @Override
        void reportWriteFailure(int group, List<String> nodeUrls) {
            cooledGroups.add(group);
            suspected.addAll(nodeUrls);
        }
    };

    private final List<String> suspected = new ArrayList<>();
    private final List<Integer> cooledGroups = new ArrayList<>();
    private final List<String> ecSuspected = new ArrayList<>();
    private int mapFetches;
    private final List<Long> assignedSizes = new ArrayList<>();
    private final List<Optional<ClusterMap.ShardRoute>> shardHeaders = new ArrayList<>();
    private boolean replicaFails;
    /** 소거 코드 코디네이터가 응답 헤더로 알려 주는 닿지 못한 조각 노드. */
    private List<String> coordinatorUnreachable = List.of();

    private final Set<String> downNodes = new HashSet<>();
    /** 사본(조각)이 손상됐다고 답하는 노드(X-Objstore-Corrupt). */
    private final Set<String> corruptNodes = new HashSet<>();
    private final List<String> readFrom = new ArrayList<>();
    private final List<String> deletedOn = new ArrayList<>();
    /** "노드|그룹" → 그 노드가 가진 그 그룹의 blob. c 는 두 그룹 모두의 구성원이다. */
    private final Map<String, List<DataNodeClient.Listed>> listings = Map.of(
            "http://c|1", List.of(listed("10000000-0000-0000-0000-000000000001")),
            "http://c|2", List.of(listed("20000000-0000-0000-0000-000000000001"),
                    listed("20000000-0000-0000-0000-000000000002")));

    private final Map<String, List<DataNodeClient.Listed>> listings2 = new java.util.HashMap<>();

    private static DataNodeClient.Listed listed(String uuid) {
        return new DataNodeClient.Listed(uuid, 1, 0);
    }

    private final DataNodeClient nodes = new DataNodeClient(null) {
        @Override
        Opened open(String node, Segment segment, Optional<ClusterMap.ShardRoute> shards) {
            readFrom.add(node);
            shardHeaders.add(shards);
            if (downNodes.contains(node)) {
                throw new NodeUnavailableException(node + " 다운", null);
            }
            if (corruptNodes.contains(node)) {
                throw NodeUnavailableException.corrupt(node + " 사본 손상", 500);
            }
            return new Opened(new ByteArrayInputStream(node.getBytes()), coordinatorUnreachable);
        }

        @Override
        void delete(String node, BlobId id) {
            if (downNodes.contains(node)) {
                throw new NodeUnavailableException(node + " 다운", null);
            }
            deletedOn.add(node);
        }

        @Override
        List<Listed> list(String node, int group, String after, Instant createdBefore, int limit) {
            if (downNodes.contains(node)) {
                throw new NodeUnavailableException(node + " 다운", null);
            }
            return listings2.getOrDefault(node + "|" + group, listings.getOrDefault(node + "|" + group, List.of())).stream()
                    .filter(l -> l.blobId().compareTo(after) > 0)
                    .limit(limit)
                    .toList();
        }

        @Override
        BlobStore.PutResult putPrimary(PlacementClient.Assignment target, InputStream content, long length) {
            if (replicaFails) {
                throw new NodeUnavailableException("복제 실패", null, List.of("http://e"));
            }
            return new BlobStore.PutResult(new BlobId(target.group(), UUID.randomUUID()), java.util.OptionalLong.empty());
        }
    };

    private final ClusterBlobStore store = new ClusterBlobStore(placement,
            new ClusterMapCache(placement, Duration.ofSeconds(5), Clock.systemUTC()), nodes);

    private static Segment segmentIn(int group) {
        return Segment.wholeBlob(new BlobId(group, UUID.randomUUID()), 10);
    }

    @Test
    void 읽기는_살아_있는_동기화_구성원부터_하고_동기화_중인_구성원은_건너뛴다() throws IOException {
        try (InputStream in = store.open(segmentIn(1))) {
            assertThat(new String(in.readAllBytes())).isEqualTo("http://c");
        }
        assertThat(readFrom).containsExactly("http://c"); // a 는 다운으로 보여 뒤로, b 는 동기화 중
    }

    @Test
    void 구성원이_실패하면_다음_구성원으로_넘어간다() throws IOException {
        downNodes.add("http://c");
        try (InputStream in = store.open(segmentIn(1))) {
            assertThat(new String(in.readAllBytes())).isEqualTo("http://a"); // 다운으로 보여도 마지막 수단으로 시도
        }
        assertThat(readFrom).containsExactly("http://c", "http://a");
    }

    @Test
    void 모든_구성원이_실패하면_저장소_불가() {
        downNodes.addAll(List.of("http://c", "http://a"));
        assertThatThrownBy(() -> store.open(segmentIn(1))).isInstanceOfSatisfying(ObjstoreException.class,
                e -> assertThat(e.type()).isEqualTo(ErrorType.STORAGE_UNAVAILABLE));
        assertThatThrownBy(() -> store.open(segmentIn(99))).isInstanceOf(ObjstoreException.class);
    }

    @Test
    void 쓰기는_크기를_알려_배정받은_그룹의_주소를_돌려준다() {
        assertThat(store.put(new ByteArrayInputStream(new byte[3]), 3).id().group()).isEqualTo(2);
        assertThat(assignedSizes).containsExactly(3L);
    }

    @Test
    void 소거_코드_그룹은_구성원_목록을_조각_순서로_실어_읽는다() throws IOException {
        ClusterMap ecMap = new ClusterMap(List.of(new GroupView(7, "ec", 4, 2, true, List.of(
                member("p", "in_sync", true), member("q", "in_sync", true), member("r", "syncing", true),
                member("s", "in_sync", false), member("t", "in_sync", true), member("u", "in_sync", true)))));
        PlacementClient ecPlacement = new PlacementClient(null) {
            @Override
            ClusterMap fetchMap() {
                return ecMap;
            }
        };
        ClusterBlobStore ecStore = new ClusterBlobStore(ecPlacement,
                new ClusterMapCache(ecPlacement, Duration.ofSeconds(5), Clock.systemUTC()), nodes);
        ecStore.open(segmentIn(7)).close();
        assertThat(readFrom).containsExactly("http://p");
        ClusterMap.ShardRoute route = shardHeaders.getLast().orElseThrow();
        assertThat(route.urls()).containsExactly("http://p", "http://q", "http://r", "http://s", "http://t", "http://u");
        assertThat(route.unavailable()).as("채우는 중(r)·다운(s)").containsExactly(2, 3);
        assertThat(route.code()).isEqualTo("4+2");
        // 복제 그룹 읽기에는 조각 목록이 없다
        store.open(segmentIn(1)).close();
        assertThat(shardHeaders.getLast()).isEmpty();
    }

    @Test
    void 쓰기가_실패하면_닿지_못한_노드를_배치_서비스에_알린다() {
        replicaFails = true;
        assertThatThrownBy(() -> store.put(new ByteArrayInputStream(new byte[3]), 3))
                .isInstanceOfSatisfying(ObjstoreException.class,
                        e -> assertThat(e.type()).isEqualTo(ErrorType.STORAGE_UNAVAILABLE));
        assertThat(suspected).containsExactly("http://e");
        assertThat(cooledGroups).as("쓰기 실패는 그룹 쉼을 함께 건다").containsExactly(2);
    }

    @Test
    void 읽기_실패_보고는_그룹_쉼을_걸지_않는다() throws IOException {
        downNodes.add("http://c");
        store.open(segmentIn(1)).close();
        assertThat(suspected).containsExactly("http://c");
        assertThat(cooledGroups).isEmpty();
    }

    @Test
    void 삭제는_닿는_구성원_모두에_보낸다() {
        downNodes.add("http://d");
        store.delete(new BlobId(2, UUID.randomUUID()));
        assertThat(deletedOn).containsExactly("http://c", "http://e");
    }

    @Test
    void 목록은_그룹을_넘어_이어진다() {
        List<StoredBlob> first = store.list(Optional.empty(), Instant.now(), 2);
        assertThat(first).extracting(b -> b.id().group()).containsExactly(1, 2);
        List<StoredBlob> rest = store.list(Optional.of(first.getLast().id()), Instant.now(), 10);
        assertThat(rest).extracting(b -> b.id().toString()).containsExactly("20000000-0000-0000-0000-000000000002");
        assertThat(rest.getFirst().id().group()).isEqualTo(2);
    }

    @Test
    void 목록은_동기화된_구성원_모두를_합쳐_놓친_삭제의_사본까지_찾는다() {
        // 그룹 2 의 d 는 잠깐 내려가 있던 동안 삭제를 놓쳐 c 에 없는 사본(…9)을 갖고 있다
        listings2.put("http://d|2", List.of(listed("20000000-0000-0000-0000-000000000001"),
                listed("20000000-0000-0000-0000-000000000009")));
        downNodes.add("http://e");
        List<StoredBlob> group2 = store.list(Optional.of(new BlobId(2, UUID.fromString("00000000-0000-0000-0000-000000000000"))),
                Instant.now(), 10);
        assertThat(group2).extracting(b -> b.id().toString()).containsExactly(
                "20000000-0000-0000-0000-000000000001", "20000000-0000-0000-0000-000000000002",
                "20000000-0000-0000-0000-000000000009");
    }

    @Test
    void 소거_코드_코디네이터가_조각을_모을_수_없다고_답하면_다른_구성원에_묻지_않는다() {
        ClusterMap ecMap = new ClusterMap(List.of(new GroupView(7, "ec", 4, 2, true, List.of(
                member("p", "in_sync", true), member("q", "in_sync", true), member("r", "in_sync", true),
                member("s", "in_sync", true), member("t", "in_sync", true), member("u", "in_sync", true)))));
        PlacementClient ecPlacement = new PlacementClient(null) {
            @Override
            ClusterMap fetchMap() {
                return ecMap;
            }

            @Override
            void suspect(List<String> nodeUrls) {
                ecSuspected.addAll(nodeUrls);
            }
        };
        DataNodeClient cannotGather = new DataNodeClient(null) {
            @Override
            Opened open(String node, Segment segment, Optional<ClusterMap.ShardRoute> shards) {
                readFrom.add(node);
                throw new NodeUnavailableException(node + ": 조각을 모을 수 없다", 503);
            }
        };
        ClusterBlobStore ecStore = new ClusterBlobStore(ecPlacement,
                new ClusterMapCache(ecPlacement, Duration.ofSeconds(5), Clock.systemUTC()), cannotGather);
        assertThatThrownBy(() -> ecStore.open(segmentIn(7))).isInstanceOf(ObjstoreException.class);
        assertThat(readFrom).containsExactly("http://p");
        assertThat(ecSuspected).as("503 은 노드가 살아서 답한 것 — 의심으로 알리지 않는다").isEmpty();
    }

    @Test
    void 읽기가_구성원에_닿지_못하면_다음_구성원에서_읽고_닿지_못한_노드를_알린다() throws IOException {
        downNodes.add("http://c");
        try (InputStream in = store.open(segmentIn(1))) {
            assertThat(new String(in.readAllBytes())).isEqualTo("http://a");
        }
        assertThat(suspected).containsExactly("http://c");
        assertThat(mapFetches).as("알린 뒤 클러스터 맵을 새로 받는다").isGreaterThanOrEqualTo(2);
        // 같은 노드는 5초 안에 다시 알리지 않는다
        store.open(segmentIn(1)).close();
        assertThat(suspected).containsExactly("http://c");
    }

    @Test
    void 모든_구성원에_닿지_못해도_알린다() {
        downNodes.addAll(List.of("http://c", "http://a"));
        assertThatThrownBy(() -> store.open(segmentIn(1))).isInstanceOf(ObjstoreException.class);
        assertThat(suspected).containsExactlyInAnyOrder("http://c", "http://a");
    }

    @Test
    void 코디네이터가_복원에_성공해도_닿지_못한_조각_노드를_알린다() throws IOException {
        coordinatorUnreachable = List.of("http://s");
        try (InputStream in = store.open(segmentIn(2))) {
            assertThat(new String(in.readAllBytes())).isEqualTo("http://c");
        }
        assertThat(suspected).containsExactly("http://s");
    }

    @Test
    void 소거_코드_읽기는_이번_요청에서_닿지_못한_구성원의_조각을_코디네이터에_힌트로_준다() throws IOException {
        ClusterMap ecMap = new ClusterMap(List.of(new GroupView(7, "ec", 4, 2, true, List.of(
                member("p", "in_sync", true), member("q", "in_sync", true), member("r", "in_sync", true),
                member("s", "in_sync", false), member("t", "in_sync", true), member("u", "in_sync", true)))));
        PlacementClient ecPlacement = new PlacementClient(null) {
            @Override
            ClusterMap fetchMap() {
                return ecMap;
            }

            @Override
            void suspect(List<String> nodeUrls) {
                ecSuspected.addAll(nodeUrls);
            }
        };
        ClusterBlobStore ecStore = new ClusterBlobStore(ecPlacement,
                new ClusterMapCache(ecPlacement, Duration.ofSeconds(5), Clock.systemUTC()), nodes);
        downNodes.addAll(List.of("http://p", "http://q"));
        ecStore.open(segmentIn(7)).close();
        assertThat(readFrom).containsExactly("http://p", "http://q", "http://r");
        assertThat(shardHeaders.get(1).orElseThrow().unavailable()).as("p 를 시도한 뒤 q 에게").containsExactly(0, 3);
        assertThat(shardHeaders.get(2).orElseThrow().unavailable()).as("맵의 다운(s) + 이번 요청의 p·q").containsExactly(0, 1, 3);
        assertThat(ecSuspected).containsExactly("http://p", "http://q");
    }

    @Test
    void 배치_서비스가_죽어_있어도_읽기는_된다() throws IOException {
        PlacementClient deadPlacement = new PlacementClient(null) {
            @Override
            ClusterMap fetchMap() {
                return clusterMap;
            }

            @Override
            void suspect(List<String> nodeUrls) {
                throw new IllegalStateException("배치 서비스 다운");
            }
        };
        ClusterBlobStore deadStore = new ClusterBlobStore(deadPlacement,
                new ClusterMapCache(deadPlacement, Duration.ofSeconds(5), Clock.systemUTC()), nodes);
        downNodes.add("http://c");
        try (InputStream in = deadStore.open(segmentIn(1))) {
            assertThat(new String(in.readAllBytes())).isEqualTo("http://a");
        }
    }

    @Test
    void 사본이_손상됐다고_답하면_다음_구성원에서_읽고_의심으로_알리지_않는다() throws IOException {
        corruptNodes.add("http://c");
        try (InputStream in = store.open(segmentIn(2))) {
            assertThat(new String(in.readAllBytes())).isEqualTo("http://d");
        }
        assertThat(readFrom).containsExactly("http://c", "http://d");
        assertThat(suspected).as("손상은 노드가 살아서 답한 것").isEmpty();
    }

    @Test
    void 소거_코드_코디네이터의_조각이_손상됐으면_다른_구성원을_코디네이터로_삼는다() throws IOException {
        ClusterMap ecMap = new ClusterMap(List.of(new GroupView(7, "ec", 4, 2, true, List.of(
                member("p", "in_sync", true), member("q", "in_sync", true), member("r", "in_sync", true),
                member("s", "in_sync", true), member("t", "in_sync", true), member("u", "in_sync", true)))));
        PlacementClient ecPlacement = new PlacementClient(null) {
            @Override
            ClusterMap fetchMap() {
                return ecMap;
            }
        };
        ClusterBlobStore ecStore = new ClusterBlobStore(ecPlacement,
                new ClusterMapCache(ecPlacement, Duration.ofSeconds(5), Clock.systemUTC()), nodes);
        corruptNodes.add("http://p");
        try (InputStream in = ecStore.open(segmentIn(7))) {
            assertThat(new String(in.readAllBytes())).isEqualTo("http://q");
        }
        assertThat(readFrom).as("503 과 달리 손상은 확정 답이 아니다").containsExactly("http://p", "http://q");
    }

    @Test
    void 쓸_그룹이_있으면_가용() {
        assertThat(store.isAvailable()).isTrue();
    }
}
