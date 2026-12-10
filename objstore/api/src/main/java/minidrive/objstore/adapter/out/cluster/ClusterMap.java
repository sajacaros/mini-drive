package minidrive.objstore.adapter.out.cluster;

import com.fasterxml.jackson.annotation.JsonProperty;
import java.util.Collection;
import java.util.Comparator;
import java.util.List;
import java.util.Optional;
import java.util.stream.IntStream;
import java.util.stream.Stream;

/** 배치 서비스의 GET /cluster 응답. 그룹 0번 구성원이 주 노드다. */
record ClusterMap(List<GroupView> groups) {

    static final ClusterMap EMPTY = new ClusterMap(List.of());

    ClusterMap {
        groups = groups == null ? List.of() : List.copyOf(groups);
    }

    /**
     * @param dataShards   소거 코드 그룹의 데이터 조각 수 k(복제 그룹이면 없음). 3-3 의 배치 서비스는 보내지 않는다 — 그때는 4+2 뿐이었다
     * @param parityShards 소거 코드 그룹의 패리티 조각 수 m
     */
    record GroupView(int id, String scheme, @JsonProperty("data_shards") Integer dataShards,
            @JsonProperty("parity_shards") Integer parityShards, boolean writable, List<MemberView> members) {

        boolean erasure() {
            return "ec".equals(scheme);
        }

        /** 소거 코드 부호 "k+m". 데이터 노드에 X-Objstore-Code 로 그대로 싣는다. */
        String code() {
            return erasureCode(dataShards, parityShards);
        }

        /**
         * 소거 코드 그룹이면 조각 경로: 부호, 구성원 주소(조각 순서 — 내려간·채우는 중인 구성원도 자리를 지킨다)와,
         * 닿지 않는다고 알려진 조각 번호(다운·의심·채우는 중). 받는 노드는 그 조각을 가장 나중에 시도한다.
         */
        Optional<ShardRoute> shardRoute() {
            if (!erasure()) {
                return Optional.empty();
            }
            List<Integer> unavailable = IntStream.range(0, members.size())
                    .filter(i -> !members.get(i).inSync() || !members.get(i).healthy())
                    .boxed()
                    .toList();
            return Optional.of(new ShardRoute(code(), members.stream().map(MemberView::url).toList(), unavailable));
        }

        /**
         * 읽을 수 있는 구성원: 동기화된 것만, 살아 있는 것을 먼저(주 노드 순서 유지). 다운으로 보이는 구성원도
         * 마지막 수단으로 넣는다 — 배치 서비스가 늦게 알았을 수도, 클러스터 맵이 낡았을 수도 있다.
         */
        List<MemberView> readable() {
            return members.stream()
                    .filter(MemberView::inSync)
                    .sorted(Comparator.comparing(member -> !member.healthy()))
                    .toList();
        }
    }

    /** 소거 코드 읽기에 싣는 조각 경로. code 는 부호 "k+m", urls 는 k+m 개. */
    record ShardRoute(String code, List<String> urls, List<Integer> unavailable) {

        /** 이번 요청에서 닿지 못한 노드의 조각 번호를 힌트에 더한다(코디네이터가 다시 기다리지 않게). */
        ShardRoute withUnreachable(Collection<String> nodeUrls) {
            if (nodeUrls.isEmpty()) {
                return this;
            }
            List<Integer> merged = IntStream.range(0, urls.size())
                    .filter(i -> unavailable.contains(i) || nodeUrls.contains(urls.get(i)))
                    .boxed()
                    .toList();
            return new ShardRoute(code, urls, merged);
        }
    }

    /**
     * 부호를 "k+m" 으로 쓴다. 부호가 없으면(3-3 의 배치 서비스) 그때의 유일한 부호 4+2.
     * 상자형(Integer)인 건 JSON 에 없을 수 있어서다 — 복제 그룹은 부호를 싣지 않고, Jackson 3 은 빠진 원시형을 거절한다.
     */
    static String erasureCode(Integer dataShards, Integer parityShards) {
        return dataShards != null && parityShards != null && dataShards > 0 && parityShards > 0
                ? dataShards + "+" + parityShards : "4+2";
    }

    record MemberView(@JsonProperty("node_id") String nodeId, String url, String state, boolean up, boolean suspect) {

        boolean inSync() {
            return "in_sync".equals(state);
        }

        boolean healthy() {
            return up && !suspect;
        }
    }

    Optional<GroupView> group(int id) {
        return groups.stream().filter(g -> g.id() == id).findFirst();
    }

    /** id 이상인 그룹을 id 순으로. */
    Stream<GroupView> groupsFrom(int id) {
        return groups.stream().filter(g -> g.id() >= id).sorted(Comparator.comparingInt(GroupView::id));
    }

    boolean hasWritableGroup() {
        return groups.stream().anyMatch(GroupView::writable);
    }
}
