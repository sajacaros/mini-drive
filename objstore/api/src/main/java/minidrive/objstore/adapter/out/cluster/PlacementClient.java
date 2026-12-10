package minidrive.objstore.adapter.out.cluster;

import com.fasterxml.jackson.annotation.JsonProperty;
import java.util.List;
import java.util.Map;
import org.springframework.http.HttpStatus;
import org.springframework.web.client.RestClient;
import org.springframework.web.client.RestClientException;

/** 배치 서비스 호출(spec 6.3절): 클러스터 맵과 쓰기 그룹 배정. */
class PlacementClient {

    private final RestClient client;

    PlacementClient(RestClient client) {
        this.client = client;
    }

    /**
     * 쓰기 대상. 복제 그룹이면 replicas 에 복제, 소거 코드 그룹이면 부호(dataShards+parityShards)로 인코딩해
     * members(조각 순서)에 조각을 흩는다.
     */
    record Assignment(int group, String scheme, @JsonProperty("data_shards") Integer dataShards,
            @JsonProperty("parity_shards") Integer parityShards, String primary, List<String> replicas, List<String> members) {

        boolean erasure() {
            return "ec".equals(scheme);
        }

        /** 소거 코드 부호 "k+m". */
        String code() {
            return ClusterMap.erasureCode(dataShards, parityShards);
        }
    }

    ClusterMap fetchMap() {
        try {
            ClusterMap map = client.get().uri("/cluster").retrieve().body(ClusterMap.class);
            return map == null ? ClusterMap.EMPTY : map;
        } catch (RestClientException e) {
            throw new NodeUnavailableException("배치 서비스에서 클러스터 맵을 받을 수 없다", e);
        }
    }

    /**
     * 데이터 경로가 닿지 못한 노드를 알린다(최선 노력). 배치 서비스는 그 노드를 직접 찔러 보고(최대 1초) 자기도 닿지
     * 못하면 다음 하트비트까지 의심으로 표시한다 — 쓰기 배정에서 빼고 클러스터 맵에 suspect 로 싣는다(spec 8.2절).
     * 확인이 끝나야 돌아온다.
     */
    void suspect(List<String> nodeUrls) {
        try {
            client.post().uri("/suspect").body(Map.of("urls", nodeUrls, "reporter", "api")).retrieve().toBodilessEntity();
        } catch (RestClientException e) {
            // 배치 서비스에 닿지 못하면 하트비트 시간 초과가 결국 같은 일을 한다.
        }
    }

    /**
     * 쓰기 실패를 알린다(최선 노력). 노드 의심(위와 같은 탐침)과 별개로 배치 서비스는 그 그룹을 짧게(기본 5초) 쓰기
     * 배정에서 뺀다 — 주·부 노드 사이만 끊겨 탐침은 성공해도 그 그룹의 쓰기는 실패하므로(spec 8.2절).
     */
    void reportWriteFailure(int group, List<String> nodeUrls) {
        try {
            client.post().uri("/suspect").body(Map.of("urls", nodeUrls, "reporter", "api", "group", group))
                    .retrieve().toBodilessEntity();
        } catch (RestClientException e) {
            // 배치 서비스에 닿지 못하면 하트비트 시간 초과가 결국 같은 일을 한다.
        }
    }

    /** size 바이트 blob 을 쓸 그룹. 크기로 복제·소거 코드(와 그 부호)를 고른다. 쓸 수 있는 그룹이 없으면(503) NodeUnavailableException. */
    Assignment assign(long size) {
        try {
            return client.post().uri("/assign?size={size}", size)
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
