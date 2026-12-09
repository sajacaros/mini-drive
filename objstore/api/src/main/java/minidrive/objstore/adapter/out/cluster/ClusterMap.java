package minidrive.objstore.adapter.out.cluster;

import com.fasterxml.jackson.annotation.JsonProperty;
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

    record GroupView(int id, String scheme, boolean writable, List<MemberView> members) {

        boolean erasure() {
            return "ec".equals(scheme);
        }

        /**
         * 소거 코드 그룹이면 조각 경로: 구성원 주소(조각 순서 — 내려간·채우는 중인 구성원도 자리를 지킨다)와,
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
            return Optional.of(new ShardRoute(members.stream().map(MemberView::url).toList(), unavailable));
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

    /** 소거 코드 읽기에 싣는 조각 경로. */
    record ShardRoute(List<String> urls, List<Integer> unavailable) {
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
