package minidrive.objstore.adapter.out.datanode;

import com.fasterxml.jackson.annotation.JsonProperty;
import java.io.InputStream;
import java.net.http.HttpClient;
import java.time.Instant;
import java.util.List;
import java.util.Optional;
import minidrive.objstore.application.port.out.BlobStore;
import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.object.BlobId;
import minidrive.objstore.domain.object.Segment;
import org.springframework.http.HttpStatus;
import org.springframework.http.MediaType;
import org.springframework.http.client.JdkClientHttpRequestFactory;
import org.springframework.stereotype.Component;
import org.springframework.web.client.RestClient;
import org.springframework.web.client.RestClientException;

/**
 * 데이터 노드(Go)의 내부 HTTP API 를 부르는 {@link BlobStore} (spec/objstore-design.md 2.1절).
 * 본문은 스트리밍으로 주고받아 힙에 올리지 않는다.
 */
@Component
class DataNodeBlobStore implements BlobStore {

    private static final String TOKEN_HEADER = "X-Objstore-Token";

    private final RestClient client;

    DataNodeBlobStore(DataNodeProperties properties) {
        HttpClient httpClient = HttpClient.newBuilder()
                .version(HttpClient.Version.HTTP_1_1)
                .connectTimeout(properties.connectTimeout())
                .build();
        this.client = RestClient.builder()
                .baseUrl(properties.url().toString())
                .requestFactory(new JdkClientHttpRequestFactory(httpClient))
                .defaultHeader(TOKEN_HEADER, properties.token())
                .build();
    }

    private record PutResponse(@JsonProperty("blob_id") String blobId, long size) {
    }

    @Override
    public BlobId put(InputStream content, long length) {
        try {
            PutResponse response = client.put()
                    .uri("/blobs")
                    .contentType(MediaType.APPLICATION_OCTET_STREAM)
                    .contentLength(length)
                    .body(out -> content.transferTo(out))
                    .retrieve()
                    .body(PutResponse.class);
            if (response == null || response.size() != length) {
                throw unavailable("데이터 노드가 받은 크기가 다르다", null);
            }
            return BlobId.parse(response.blobId());
        } catch (RestClientException e) {
            throw unavailable("blob 저장 실패", e);
        }
    }

    @Override
    public InputStream open(Segment segment) {
        long last = segment.offset() + segment.length() - 1;
        try {
            return client.get()
                    .uri("/blobs/{id}", segment.blobId().toString())
                    .header("Range", "bytes=%d-%d".formatted(segment.offset(), last))
                    .exchange((request, response) -> {
                        if (response.getStatusCode().value() != HttpStatus.PARTIAL_CONTENT.value()
                                && response.getStatusCode().value() != HttpStatus.OK.value()) {
                            response.close();
                            throw new ObjstoreException(ErrorType.STORAGE_UNAVAILABLE,
                                    "blob %s 을 읽을 수 없다: %s".formatted(segment.blobId(), response.getStatusCode()));
                        }
                        return response.getBody();
                    }, false);
        } catch (RestClientException e) {
            throw unavailable("blob 읽기 실패", e);
        }
    }

    @Override
    public void delete(BlobId id) {
        try {
            client.delete().uri("/blobs/{id}", id.toString()).retrieve().toBodilessEntity();
        } catch (RestClientException e) {
            // 지우지 못한 blob 은 아무도 가리키지 않으므로 쓰레기 수집이 치운다.
        }
    }

    @Override
    public boolean isAvailable() {
        try {
            return client.get().uri("/health").retrieve().toBodilessEntity().getStatusCode().is2xxSuccessful();
        } catch (RestClientException e) {
            return false;
        }
    }

    private record ListedBlob(@JsonProperty("blob_id") String blobId, long size,
                              @JsonProperty("created_at") long createdAt) {
    }

    private record ListResponse(List<ListedBlob> blobs) {
    }

    @Override
    public List<StoredBlob> list(Optional<BlobId> after, Instant createdBefore, int limit) {
        try {
            ListResponse response = client.get()
                    .uri(uri -> uri.path("/blobs")
                            .queryParam("after", after.map(BlobId::toString).orElse(""))
                            .queryParam("created_before", createdBefore.toEpochMilli())
                            .queryParam("limit", limit)
                            .build())
                    .retrieve()
                    .body(ListResponse.class);
            if (response == null || response.blobs() == null) {
                return List.of();
            }
            return response.blobs().stream()
                    .map(b -> new StoredBlob(BlobId.parse(b.blobId()), b.size(), Instant.ofEpochMilli(b.createdAt())))
                    .toList();
        } catch (RestClientException e) {
            throw unavailable("blob 목록 실패", e);
        }
    }

    private static ObjstoreException unavailable(String message, Throwable cause) {
        return new ObjstoreException(ErrorType.STORAGE_UNAVAILABLE, message, cause);
    }
}
