package minidrive.objstore.adapter.out.cluster;

import java.util.List;
import java.util.Map;
import org.springframework.http.HttpStatus;
import org.springframework.web.client.RestClient;
import org.springframework.web.client.RestClientException;

/** 배치 서비스 호출(spec 10.3절): 클러스터 맵과 쓰기 그룹 배정. */
class PlacementClient {

    private final RestClient client;

    PlacementClient(RestClient client) {
        this.client = client;
    }

    record Assignment(int group, String primary, List<String> replicas) {
    }

    ClusterMap fetchMap() {
        try {
            ClusterMap map = client.get().uri("/cluster").retrieve().body(ClusterMap.class);
            return map == null ? ClusterMap.EMPTY : map;
        } catch (RestClientException e) {
            throw new NodeUnavailableException("배치 서비스에서 클러스터 맵을 받을 수 없다", e);
        }
    }

    /** 데이터 경로가 닿지 못한 노드를 알린다(최선 노력). 배치 서비스는 다음 하트비트까지 그 노드를 쓰기 배정에서 뺀다. */
    void suspect(List<String> nodeUrls) {
        try {
            client.post().uri("/suspect").body(Map.of("urls", nodeUrls)).retrieve().toBodilessEntity();
        } catch (RestClientException e) {
            // 배치 서비스에 닿지 못하면 하트비트 시간 초과가 결국 같은 일을 한다.
        }
    }

    /** 쓸 수 있는 그룹이 없으면(503) NodeUnavailableException. */
    Assignment assign() {
        try {
            return client.post().uri("/assign")
                    .retrieve()
                    .onStatus(status -> status.value() == HttpStatus.SERVICE_UNAVAILABLE.value(), (request, response) -> {
                        throw new NodeUnavailableException("쓸 수 있는 복제 그룹이 없다", null);
                    })
                    .body(Assignment.class);
        } catch (RestClientException e) {
            throw new NodeUnavailableException("배치 서비스에서 쓰기 그룹을 받을 수 없다", e);
        }
    }
}
