package minidrive.objstore.adapter.out.cluster;

import com.fasterxml.jackson.annotation.JsonProperty;
import java.io.FilterInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.time.Instant;
import java.util.Arrays;
import java.util.List;
import java.util.Optional;
import java.util.OptionalLong;
import java.util.UUID;
import java.util.stream.Collectors;
import minidrive.objstore.application.port.out.BlobStore;
import minidrive.objstore.domain.object.BlobId;
import minidrive.objstore.domain.object.Segment;
import org.springframework.http.MediaType;
import org.springframework.web.client.RestClient;
import org.springframework.web.client.RestClientException;

/** 데이터 노드 하나에 보내는 요청(spec 2.3·6.3절). 노드 주소는 요청마다 받는다. */
class DataNodeClient {

    static final String REPLICAS_HEADER = "X-Objstore-Replicas";
    /** 소거 코드 그룹의 구성원 주소(조각 순서). 쓰기면 주 노드가 조각을 흩고, 읽기면 받은 노드가 조각을 모은다. */
    static final String SHARDS_HEADER = "X-Objstore-Shards";
    /** 소거 코드 그룹의 부호 "k+m"(예: 8+4). 노드는 조각 수로 부호를 짐작하지 않는다(spec 6.2절). */
    static final String CODE_HEADER = "X-Objstore-Code";
    /** 닿지 않는다고 알려진 조각 번호. 받은 노드가 그 조각을 가장 나중에 시도한다(멈춘 노드 이름 풀이를 기다리지 않게). */
    static final String UNAVAILABLE_HEADER = "X-Objstore-Shards-Unavailable";
    /** 코디네이터가 조각을 모으며 닿지 못한 노드 주소(쉼표 구분). 복원해 200 을 줄 때도 온다(spec 8.2절). */
    static final String UNREACHABLE_HEADER = "X-Objstore-Unreachable";
    /** 노드가 자기 사본(조각)이 손상됐다고 답할 때(500) 붙는다. 읽기 전에 CRC 를 맞춰 보고 바이트 없이 답한다(spec 3.5절). */
    static final String CORRUPT_HEADER = "X-Objstore-Corrupt";

    private final RestClient client;

    DataNodeClient(RestClient client) {
        this.client = client;
    }

    private record PutResponse(@JsonProperty("blob_id") String blobId, int group, long size, Long crc32c) {
    }

    /** 주 노드가 부 노드 복제에 실패했을 때(502)의 응답. */
    private record ReplicationFailure(String error, @JsonProperty("failed_replicas") List<String> failedReplicas) {
    }

    /** 연 본문과, 소거 코드 코디네이터가 알려 준 닿지 못한 조각 노드. */
    record Opened(InputStream body, List<String> unreachable) {

        Opened {
            unreachable = unreachable == null ? List.of() : List.copyOf(unreachable);
        }
    }

    record Listed(@JsonProperty("blob_id") String blobId, long size, @JsonProperty("created_at") long createdAt) {
    }

    private record ListResponse(List<Listed> blobs) {
    }

    /**
     * 주 노드에 쓰고 부 노드 복제까지 끝나야 돌아온다. 실패하면 닿지 못한 노드를 예외에 싣는다 —
     * 주 노드에 연결조차 못 했으면 주 노드, 복제가 실패했으면(502) 주 노드가 알려 준 부 노드.
     */
    BlobStore.PutResult putPrimary(PlacementClient.Assignment target, InputStream content, long length) {
        String primary = target.primary();
        int group = target.group();
        SourceTrackingInputStream source = new SourceTrackingInputStream(content);
        PutResponse response;
        try {
            response = client.put()
                    .uri(primary + "/blobs?group={group}", group)
                    .headers(headers -> {
                        if (target.erasure()) {
                            headers.set(SHARDS_HEADER, String.join(",", target.members()));
                            headers.set(CODE_HEADER, target.code());
                        } else {
                            headers.set(REPLICAS_HEADER, String.join(",", target.replicas()));
                        }
                    })
                    .contentType(MediaType.APPLICATION_OCTET_STREAM)
                    .contentLength(length)
                    .body(source::copyTo)
                    .exchange((request, reply) -> {
                        int status = reply.getStatusCode().value();
                        if (status == 201) {
                            return reply.bodyTo(PutResponse.class);
                        }
                        if (status == 502) {
                            ReplicationFailure failure = reply.bodyTo(ReplicationFailure.class);
                            List<String> failed = failure == null || failure.failedReplicas() == null
                                    ? List.of() : failure.failedReplicas();
                            throw new NodeUnavailableException(primary + ": " + (failure == null ? "복제 실패" : failure.error()),
                                    null, failed);
                        }
                        if (status == 413) {
                            // 데이터 노드는 검증 상한(VerifyMax)보다 큰 새 blob 을 거절한다(spec 4.4절). API 스트라이프 크기가
                            // 그보다 크다는 뜻 — 다시 시도해도 같으므로 503 이 아니라 설정 오류(500)로 드러낸다
                            throw new IllegalStateException(primary + ": 데이터 노드가 " + length
                                    + " 바이트 blob 을 거절했다(413) — OBJSTORE_STRIPE_SIZE 가 데이터 노드 검증 상한보다 크다");
                        }
                        throw new NodeUnavailableException(primary + ": 쓰기 실패 " + status, null);
                    });
        } catch (RestClientException e) {
            if (source.failed()) {
                // 클라이언트 본문을 읽다 실패했다(클라이언트가 끊었다) — 노드 탓이 아니므로 쓰기 실패로 알리지 않는다
                throw new NodeUnavailableException(primary + ": 클라이언트 본문을 읽지 못했다", e);
            }
            throw new NodeUnavailableException(primary + ": 쓰기 실패", e, List.of(primary));
        }
        if (response == null || response.size() != length || response.group() != group) {
            throw new NodeUnavailableException(primary + ": 주 노드가 받은 내용이 요청과 다르다", null);
        }
        // 데이터 노드가 받은 바이트의 CRC32C(복제는 주 노드 needle 의 CRC, 소거 코드는 주 노드가 받아 둔 원본의 CRC)
        return new BlobStore.PutResult(new BlobId(group, UUID.fromString(response.blobId())),
                response.crc32c() == null ? OptionalLong.empty() : OptionalLong.of(response.crc32c()));
    }

    /** 보낼 본문을 읽다 난 오류인지 기억한다 — 노드로 보내는 쪽 오류와 가리려고. */
    private static final class SourceTrackingInputStream extends FilterInputStream {
        private boolean failed;

        SourceTrackingInputStream(InputStream in) {
            super(in);
        }

        boolean failed() {
            return failed;
        }

        /** 끝까지 out 으로 옮긴다. transferTo 는 FilterInputStream 이 아래 스트림에 넘길 수 있어 직접 돈다. */
        void copyTo(OutputStream out) throws IOException {
            byte[] buffer = new byte[64 * 1024];
            int n;
            while ((n = read(buffer, 0, buffer.length)) >= 0) {
                out.write(buffer, 0, n);
            }
        }

        @Override
        public int read() throws IOException {
            try {
                return super.read();
            } catch (IOException | RuntimeException e) {
                failed = true;
                throw e;
            }
        }

        @Override
        public int read(byte[] buffer, int offset, int length) throws IOException {
            try {
                return super.read(buffer, offset, length);
            } catch (IOException | RuntimeException e) {
                failed = true;
                throw e;
            }
        }
    }

    /** @param shards 소거 코드 그룹이면 조각 경로. 받은 노드가 조각을 모아(필요하면 복원해) 준다. */
    Opened open(String node, Segment segment, Optional<ClusterMap.ShardRoute> shards) {
        long last = segment.offset() + segment.length() - 1;
        try {
            return client.get()
                    .uri(node + "/blobs/{id}", segment.blobId().toString())
                    .header("Range", "bytes=%d-%d".formatted(segment.offset(), last))
                    .headers(headers -> shards.ifPresent(route -> {
                        headers.set(SHARDS_HEADER, String.join(",", route.urls()));
                        headers.set(CODE_HEADER, route.code());
                        if (!route.unavailable().isEmpty()) {
                            headers.set(UNAVAILABLE_HEADER, route.unavailable().stream().map(String::valueOf)
                                    .collect(Collectors.joining(",")));
                        }
                    }))
                    .exchange((request, response) -> {
                        int status = response.getStatusCode().value();
                        if (status != 200 && status != 206) {
                            boolean corrupt = response.getHeaders().containsHeader(CORRUPT_HEADER);
                            response.close();
                            String message = node + ": blob " + segment.blobId() + " 읽기 " + status;
                            throw corrupt ? NodeUnavailableException.corrupt(message + " (사본 손상)", status)
                                    : new NodeUnavailableException(message, status);
                        }
                        String unreachable = response.getHeaders().getFirst(UNREACHABLE_HEADER);
                        List<String> urls = unreachable == null ? List.of() : Arrays.stream(unreachable.split(","))
                                .map(String::trim).filter(s -> !s.isEmpty()).toList();
                        return new Opened(response.getBody(), urls);
                    }, false);
        } catch (RestClientException e) {
            throw new NodeUnavailableException(node + ": 읽기 실패", e);
        }
    }

    void delete(String node, BlobId id) {
        try {
            client.delete().uri(node + "/blobs/{id}", id.toString()).retrieve().toBodilessEntity();
        } catch (RestClientException e) {
            throw new NodeUnavailableException(node + ": 삭제 실패", e);
        }
    }

    List<Listed> list(String node, int group, String after, Instant createdBefore, int limit) {
        try {
            ListResponse response = client.get()
                    .uri(node + "/blobs?group={group}&after={after}&created_before={before}&limit={limit}",
                            group, after, createdBefore.toEpochMilli(), limit)
                    .retrieve()
                    .body(ListResponse.class);
            return response == null || response.blobs() == null ? List.of() : response.blobs();
        } catch (RestClientException e) {
            throw new NodeUnavailableException(node + ": 목록 실패", e);
        }
    }
}
