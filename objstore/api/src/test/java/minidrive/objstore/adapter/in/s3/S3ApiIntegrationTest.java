package minidrive.objstore.adapter.in.s3;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.net.HttpURLConnection;
import java.net.URI;
import java.net.URL;
import java.security.MessageDigest;
import java.time.Duration;
import java.util.ArrayList;
import java.util.HexFormat;
import java.util.List;
import java.util.Map;
import java.util.Random;
import minidrive.objstore.InMemoryBlobStore;
import minidrive.objstore.TestcontainersConfiguration;
import minidrive.objstore.application.port.out.BlobStore;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.boot.test.context.TestConfiguration;
import org.springframework.boot.test.web.server.LocalServerPort;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Import;
import org.springframework.context.annotation.Primary;
import software.amazon.awssdk.auth.credentials.AwsBasicCredentials;
import software.amazon.awssdk.auth.credentials.StaticCredentialsProvider;
import software.amazon.awssdk.core.ResponseBytes;
import software.amazon.awssdk.core.checksums.RequestChecksumCalculation;
import software.amazon.awssdk.core.checksums.ResponseChecksumValidation;
import software.amazon.awssdk.core.sync.RequestBody;
import software.amazon.awssdk.http.urlconnection.UrlConnectionHttpClient;
import software.amazon.awssdk.regions.Region;
import software.amazon.awssdk.services.s3.S3Client;
import software.amazon.awssdk.services.s3.S3Configuration;
import software.amazon.awssdk.services.s3.model.CompletedMultipartUpload;
import software.amazon.awssdk.services.s3.model.CompletedPart;
import software.amazon.awssdk.services.s3.model.GetObjectResponse;
import software.amazon.awssdk.services.s3.model.HeadObjectResponse;
import software.amazon.awssdk.services.s3.model.ListObjectsV2Response;
import software.amazon.awssdk.services.s3.model.ListPartsResponse;
import software.amazon.awssdk.services.s3.model.MetadataDirective;
import software.amazon.awssdk.services.s3.model.ObjectIdentifier;
import software.amazon.awssdk.services.s3.model.S3Exception;
import software.amazon.awssdk.services.s3.model.S3Object;
import software.amazon.awssdk.services.s3.presigner.S3Presigner;

/**
 * 실제 S3 클라이언트(AWS SDK v2)로 서버를 두드린다. 메타데이터는 실제 PostgreSQL(Testcontainers),
 * 데이터 저장소는 포트 뒤에 메모리 구현을 끼운다.
 */
@SpringBootTest(
        webEnvironment = SpringBootTest.WebEnvironment.RANDOM_PORT,
        properties = {
                "objstore.credentials.access-key=test-access",
                "objstore.credentials.secret-key=test-secret",
                "objstore.bootstrap-bucket=minidrive",
        })
@Import({TestcontainersConfiguration.class, S3ApiIntegrationTest.BlobStoreConfig.class})
class S3ApiIntegrationTest {

    private static final String BUCKET = "minidrive";
    private static final int MIB = 1024 * 1024;

    @TestConfiguration
    static class BlobStoreConfig {
        @Bean
        @Primary
        BlobStore inMemoryBlobStore() {
            return new InMemoryBlobStore();
        }
    }

    @LocalServerPort
    int port;

    @org.springframework.beans.factory.annotation.Autowired
    BlobStore blobStore;

    private S3Client s3;

    @BeforeEach
    void client() {
        s3 = client("test-secret");
    }

    private S3Client client(String secret) {
        return S3Client.builder()
                .endpointOverride(endpoint())
                .region(Region.US_EAST_1)
                .credentialsProvider(StaticCredentialsProvider.create(AwsBasicCredentials.create("test-access", secret)))
                // aws-chunked(스트리밍 서명)는 지원하지 않는다 — Mini Drive 의 boto3 설정처럼 본문 전체를 서명하게 한다.
                .serviceConfiguration(S3Configuration.builder().pathStyleAccessEnabled(true).chunkedEncodingEnabled(false).build())
                .requestChecksumCalculation(RequestChecksumCalculation.WHEN_REQUIRED)
                .responseChecksumValidation(ResponseChecksumValidation.WHEN_REQUIRED)
                .httpClient(UrlConnectionHttpClient.create())
                .build();
    }

    private URI endpoint() {
        return URI.create("http://localhost:" + port);
    }

    private static byte[] random(int size) {
        byte[] data = new byte[size];
        new Random(size).nextBytes(data);
        return data;
    }

    private static String md5Hex(byte[] data) throws Exception {
        return HexFormat.of().formatHex(MessageDigest.getInstance("MD5").digest(data));
    }

    private void put(String key, byte[] data) {
        s3.putObject(b -> b.bucket(BUCKET).key(key).contentType("application/octet-stream"), RequestBody.fromBytes(data));
    }

    private byte[] get(String key) {
        return s3.getObjectAsBytes(b -> b.bucket(BUCKET).key(key)).asByteArray();
    }

    private static int status(Runnable call) {
        try {
            call.run();
            return 200;
        } catch (S3Exception e) {
            return e.statusCode();
        }
    }

    @Test
    void 기동하면_기본_버킷이_있고_없는_버킷은_404() {
        s3.headBucket(b -> b.bucket(BUCKET));
        assertThat(status(() -> s3.headBucket(b -> b.bucket("no-such-bucket")))).isEqualTo(404);
    }

    @Test
    void 올리고_받고_메타데이터를_확인하고_지운다() throws Exception {
        byte[] data = random(100_000);
        String key = "users/1/한글 파일+(1).txt";
        s3.putObject(b -> b.bucket(BUCKET).key(key).contentType("text/plain").metadata(Map.of("author", "alex")),
                RequestBody.fromBytes(data));

        HeadObjectResponse head = s3.headObject(b -> b.bucket(BUCKET).key(key));
        assertThat(head.contentLength()).isEqualTo(data.length);
        assertThat(head.contentType()).isEqualTo("text/plain");
        assertThat(head.metadata()).containsEntry("author", "alex");
        assertThat(head.eTag()).isEqualTo("\"" + md5Hex(data) + "\"");
        assertThat(get(key)).isEqualTo(data);

        s3.deleteObject(b -> b.bucket(BUCKET).key(key));
        assertThat(status(() -> s3.headObject(b -> b.bucket(BUCKET).key(key)))).isEqualTo(404);
        assertThatThrownBy(() -> get(key)).isInstanceOfSatisfying(S3Exception.class,
                e -> assertThat(e.awsErrorDetails().errorCode()).isEqualTo("NoSuchKey"));
        s3.deleteObject(b -> b.bucket(BUCKET).key(key)); // 없는 키 삭제도 성공
    }

    @Test
    void 덮어쓰면_새_내용이_남는다() {
        put("overwrite", random(10));
        byte[] second = random(20);
        put("overwrite", second);
        assertThat(get("overwrite")).isEqualTo(second);
    }

    @Test
    void 범위_요청과_조건부_요청() {
        byte[] data = random(1000);
        put("range", data);
        ResponseBytes<GetObjectResponse> part = s3.getObjectAsBytes(b -> b.bucket(BUCKET).key("range").range("bytes=100-199"));
        assertThat(part.asByteArray()).isEqualTo(java.util.Arrays.copyOfRange(data, 100, 200));
        assertThat(part.response().contentRange()).isEqualTo("bytes 100-199/1000");

        assertThat(status(() -> s3.getObject(b -> b.bucket(BUCKET).key("range").range("bytes=5000-")))).isEqualTo(416);

        String etag = s3.headObject(b -> b.bucket(BUCKET).key("range")).eTag();
        assertThat(status(() -> s3.getObject(b -> b.bucket(BUCKET).key("range").ifNoneMatch(etag)))).isEqualTo(304);
        assertThat(status(() -> s3.getObject(b -> b.bucket(BUCKET).key("range").ifMatch("\"other\"")))).isEqualTo(412);
    }

    @Test
    void 복사는_바이트를_옮기지_않고_같은_내용을_가리킨다() {
        byte[] data = random(5000);
        s3.putObject(b -> b.bucket(BUCKET).key("copy/src").contentType("image/png"), RequestBody.fromBytes(data));
        s3.copyObject(b -> b.sourceBucket(BUCKET).sourceKey("copy/src").destinationBucket(BUCKET).destinationKey("copy/dst"));
        assertThat(get("copy/dst")).isEqualTo(data);
        assertThat(s3.headObject(b -> b.bucket(BUCKET).key("copy/dst")).contentType()).isEqualTo("image/png");

        s3.copyObject(b -> b.sourceBucket(BUCKET).sourceKey("copy/src").destinationBucket(BUCKET).destinationKey("copy/replaced")
                .metadataDirective(MetadataDirective.REPLACE).contentType("text/plain"));
        assertThat(s3.headObject(b -> b.bucket(BUCKET).key("copy/replaced")).contentType()).isEqualTo("text/plain");

        s3.deleteObject(b -> b.bucket(BUCKET).key("copy/src"));
        assertThat(get("copy/dst")).isEqualTo(data); // 원본을 지워도 복사본은 남는다
    }

    @Test
    void 목록은_접두어와_구분자로_나누고_페이지를_이어_읽는다() {
        for (String key : List.of("list/a.txt", "list/docs/1", "list/docs/2", "list/docs/sub/3", "list/img/x", "list/z+1.txt")) {
            put(key, random(3));
        }
        ListObjectsV2Response folder = s3.listObjectsV2(b -> b.bucket(BUCKET).prefix("list/").delimiter("/"));
        assertThat(folder.contents()).extracting(S3Object::key).containsExactly("list/a.txt", "list/z+1.txt");
        assertThat(folder.commonPrefixes()).extracting(p -> p.prefix()).containsExactly("list/docs/", "list/img/");

        List<String> all = new ArrayList<>();
        s3.listObjectsV2Paginator(b -> b.bucket(BUCKET).prefix("list/").maxKeys(2))
                .contents().forEach(o -> all.add(o.key()));
        assertThat(all).containsExactly("list/a.txt", "list/docs/1", "list/docs/2", "list/docs/sub/3", "list/img/x", "list/z+1.txt");
    }

    @Test
    void 목록_v1_은_marker_로_이어_읽는다() {
        for (String key : List.of("v1/a", "v1/d/1", "v1/d/2", "v1/z")) {
            put(key, random(3));
        }
        List<String> seen = new ArrayList<>();
        String marker = null;
        while (true) {
            String from = marker;
            var page = s3.listObjects(b -> b.bucket(BUCKET).prefix("v1/").delimiter("/").maxKeys(1).marker(from));
            page.contents().forEach(o -> seen.add(o.key()));
            page.commonPrefixes().forEach(p -> seen.add(p.prefix()));
            if (!page.isTruncated()) {
                break;
            }
            marker = page.nextMarker();
        }
        assertThat(seen).containsExactly("v1/a", "v1/d/", "v1/z");
    }

    @Test
    void 여러_객체를_한_번에_지운다() {
        put("bulk/1", random(1));
        put("bulk/2", random(1));
        var result = s3.deleteObjects(b -> b.bucket(BUCKET).delete(d -> d.quiet(true).objects(
                ObjectIdentifier.builder().key("bulk/1").build(),
                ObjectIdentifier.builder().key("bulk/2").build(),
                ObjectIdentifier.builder().key("bulk/none").build())));
        assertThat(result.errors()).isEmpty();
        assertThat(s3.listObjectsV2(b -> b.bucket(BUCKET).prefix("bulk/")).contents()).isEmpty();
    }

    @Test
    void 멀티파트_업로드는_파트를_이어_붙이고_재시도와_목록을_지원한다() {
        String key = "big/file.bin";
        String uploadId = s3.createMultipartUpload(b -> b.bucket(BUCKET).key(key).contentType("video/mp4")).uploadId();
        byte[] p1 = random(5 * MIB), p2 = random(5 * MIB + 1), p3 = random(1234);
        List<CompletedPart> parts = new ArrayList<>();
        int number = 1;
        for (byte[] data : List.of(p1, p2, p3)) {
            int n = number++;
            String etag = s3.uploadPart(b -> b.bucket(BUCKET).key(key).uploadId(uploadId).partNumber(n),
                    RequestBody.fromBytes(data)).eTag();
            parts.add(CompletedPart.builder().partNumber(n).eTag(etag).build());
        }
        // 같은 번호를 다시 올리면 덮어쓴다(재시도)
        String retried = s3.uploadPart(b -> b.bucket(BUCKET).key(key).uploadId(uploadId).partNumber(3),
                RequestBody.fromBytes(p3)).eTag();
        assertThat(retried).isEqualTo(parts.get(2).eTag());

        ListPartsResponse firstPage = s3.listParts(b -> b.bucket(BUCKET).key(key).uploadId(uploadId).maxParts(2));
        assertThat(firstPage.isTruncated()).isTrue();
        assertThat(firstPage.parts()).hasSize(2);
        ListPartsResponse secondPage = s3.listParts(b -> b.bucket(BUCKET).key(key).uploadId(uploadId)
                .partNumberMarker(firstPage.nextPartNumberMarker()));
        assertThat(secondPage.parts()).extracting(p -> p.partNumber()).containsExactly(3);
        assertThat(secondPage.parts().getFirst().size()).isEqualTo(1234L);

        String etag = s3.completeMultipartUpload(b -> b.bucket(BUCKET).key(key).uploadId(uploadId)
                .multipartUpload(CompletedMultipartUpload.builder().parts(parts).build())).eTag();
        assertThat(etag).endsWith("-3\"");

        ByteArrayOutputStream expected = new ByteArrayOutputStream();
        expected.writeBytes(p1);
        expected.writeBytes(p2);
        expected.writeBytes(p3);
        assertThat(get(key)).isEqualTo(expected.toByteArray());
        assertThat(s3.headObject(b -> b.bucket(BUCKET).key(key)).contentType()).isEqualTo("video/mp4");
        // 경계(5 MiB)를 넘는 범위 읽기
        byte[] across = s3.getObjectAsBytes(b -> b.bucket(BUCKET).key(key).range("bytes=%d-%d".formatted(5 * MIB - 2, 5 * MIB + 1))).asByteArray();
        assertThat(across).isEqualTo(java.util.Arrays.copyOfRange(expected.toByteArray(), 5 * MIB - 2, 5 * MIB + 2));

        // 완료된 업로드는 더 없다
        assertThat(status(() -> s3.listParts(b -> b.bucket(BUCKET).key(key).uploadId(uploadId)))).isEqualTo(404);
    }

    /** 3-10: 본문은 8 MiB 스트라이프마다 blob 하나 — 클라이언트 단위가 커도 blob 은 8 MiB 를 넘지 않는다(spec 4.4절). */
    @Test
    void 큰_본문은_스트라이프로_잘려_저장되고_한_객체로_읽힌다() throws Exception {
        int stripe = 8 * MIB;
        byte[] data = random(2 * stripe + 5);
        put("stripe/single", data);
        assertThat(get("stripe/single")).isEqualTo(data);
        HeadObjectResponse head = s3.headObject(b -> b.bucket(BUCKET).key("stripe/single"));
        assertThat(head.contentLength()).isEqualTo(data.length);
        assertThat(head.eTag()).as("ETag 는 본문 전체의 MD5 그대로").isEqualTo("\"" + md5Hex(data) + "\"");
        for (int[] range : new int[][] {{stripe - 3, stripe + 2}, {stripe, stripe}, {2 * stripe - 1, 2 * stripe + 4},
                {0, 3 * MIB}, {data.length - 1, data.length - 1}}) {
            byte[] got = s3.getObjectAsBytes(b -> b.bucket(BUCKET).key("stripe/single")
                    .range("bytes=%d-%d".formatted(range[0], range[1]))).asByteArray();
            assertThat(got).as("bytes=%d-%d", range[0], range[1])
                    .isEqualTo(java.util.Arrays.copyOfRange(data, range[0], range[1] + 1));
        }

        // 멀티파트: 10 MiB 파트(→ 8 + 2) 를 다른 내용으로 다시 올린 뒤 완료
        String key = "stripe/multipart";
        String uploadId = s3.createMultipartUpload(b -> b.bucket(BUCKET).key(key)).uploadId();
        byte[] first = random(10 * MIB), replaced = random(10 * MIB + 1), last = random(3);
        s3.uploadPart(b -> b.bucket(BUCKET).key(key).uploadId(uploadId).partNumber(1), RequestBody.fromBytes(first));
        String e1 = s3.uploadPart(b -> b.bucket(BUCKET).key(key).uploadId(uploadId).partNumber(1),
                RequestBody.fromBytes(replaced)).eTag();
        String e2 = s3.uploadPart(b -> b.bucket(BUCKET).key(key).uploadId(uploadId).partNumber(2),
                RequestBody.fromBytes(last)).eTag();
        assertThat(e1).isEqualTo("\"" + md5Hex(replaced) + "\"");
        assertThat(s3.listParts(b -> b.bucket(BUCKET).key(key).uploadId(uploadId)).parts().getFirst().size())
                .isEqualTo(replaced.length);
        s3.completeMultipartUpload(b -> b.bucket(BUCKET).key(key).uploadId(uploadId).multipartUpload(
                CompletedMultipartUpload.builder().parts(CompletedPart.builder().partNumber(1).eTag(e1).build(),
                        CompletedPart.builder().partNumber(2).eTag(e2).build()).build()));
        ByteArrayOutputStream expected = new ByteArrayOutputStream();
        expected.writeBytes(replaced);
        expected.writeBytes(last);
        byte[] whole = expected.toByteArray();
        assertThat(get(key)).isEqualTo(whole);
        // 스트라이프 경계(8 MiB)와 파트 경계(10 MiB + 1)를 함께 넘는 범위
        byte[] across = s3.getObjectAsBytes(b -> b.bucket(BUCKET).key(key)
                .range("bytes=%d-%d".formatted(stripe - 1, whole.length - 1))).asByteArray();
        assertThat(across).isEqualTo(java.util.Arrays.copyOfRange(whole, stripe - 1, whole.length));

        // 파트 복사는 원본 blob 의 일부 구간을 가리킬 뿐이라 blob 이 커지지 않는다
        String copyKey = "stripe/copy";
        String copyUpload = s3.createMultipartUpload(b -> b.bucket(BUCKET).key(copyKey)).uploadId();
        String ce = s3.uploadPartCopy(b -> b.sourceBucket(BUCKET).sourceKey("stripe/single").destinationBucket(BUCKET)
                .destinationKey(copyKey).uploadId(copyUpload).partNumber(1)
                .copySourceRange("bytes=%d-%d".formatted(stripe - 10, 2 * stripe + 4))).copyPartResult().eTag();
        s3.completeMultipartUpload(b -> b.bucket(BUCKET).key(copyKey).uploadId(copyUpload).multipartUpload(
                CompletedMultipartUpload.builder().parts(CompletedPart.builder().partNumber(1).eTag(ce).build()).build()));
        assertThat(get(copyKey)).isEqualTo(java.util.Arrays.copyOfRange(data, stripe - 10, 2 * stripe + 5));

        assertThat(((InMemoryBlobStore) blobStore).list(java.util.Optional.empty(), java.time.Instant.MAX, Integer.MAX_VALUE))
                .as("어떤 blob 도 스트라이프보다 크지 않다")
                .allSatisfy(blob -> assertThat(blob.size()).isLessThanOrEqualTo(stripe));
    }

    @Test
    void 추가_체크섬은_본문과_대조하고_응답에_되돌려_준다() {
        byte[] data = random(300 * 1024);
        // SDK 가 계산해 헤더로 싣는다(평문 HTTP + 본문 서명이라 끝에 싣지 않는다)
        var crc32c = s3.putObject(b -> b.bucket(BUCKET).key("checksum/crc32c")
                .checksumAlgorithm(software.amazon.awssdk.services.s3.model.ChecksumAlgorithm.CRC32_C), RequestBody.fromBytes(data));
        assertThat(crc32c.checksumCRC32C()).isEqualTo(base64(minidrive.objstore.domain.object.ChecksumAlgorithm.CRC32C, data));
        var sha256 = s3.putObject(b -> b.bucket(BUCKET).key("checksum/sha256")
                .checksumAlgorithm(software.amazon.awssdk.services.s3.model.ChecksumAlgorithm.SHA256), RequestBody.fromBytes(data));
        assertThat(sha256.checksumSHA256()).isEqualTo(base64(minidrive.objstore.domain.object.ChecksumAlgorithm.SHA256, data));
        assertThat(get("checksum/crc32c")).isEqualTo(data);

        // 틀린 값을 주면 BadDigest, 객체는 생기지 않는다
        String wrong = base64(minidrive.objstore.domain.object.ChecksumAlgorithm.CRC32C, random(10));
        assertThatThrownBy(() -> s3.putObject(b -> b.bucket(BUCKET).key("checksum/wrong").checksumCRC32C(wrong),
                RequestBody.fromBytes(data)))
                .isInstanceOfSatisfying(S3Exception.class, e -> {
                    assertThat(e.statusCode()).isEqualTo(400);
                    assertThat(e.awsErrorDetails().errorCode()).isEqualTo("BadDigest");
                });
        assertThat(status(() -> s3.headObject(b -> b.bucket(BUCKET).key("checksum/wrong")))).isEqualTo(404);

        // 파트에도
        String key = "checksum/multipart";
        String uploadId = s3.createMultipartUpload(b -> b.bucket(BUCKET).key(key)).uploadId();
        var part = s3.uploadPart(b -> b.bucket(BUCKET).key(key).uploadId(uploadId).partNumber(1)
                .checksumAlgorithm(software.amazon.awssdk.services.s3.model.ChecksumAlgorithm.CRC32), RequestBody.fromBytes(data));
        assertThat(part.checksumCRC32()).isEqualTo(base64(minidrive.objstore.domain.object.ChecksumAlgorithm.CRC32, data));
        assertThatThrownBy(() -> s3.uploadPart(b -> b.bucket(BUCKET).key(key).uploadId(uploadId).partNumber(2)
                .checksumCRC32(wrong), RequestBody.fromBytes(data)))
                .isInstanceOfSatisfying(S3Exception.class, e -> assertThat(e.awsErrorDetails().errorCode()).isEqualTo("BadDigest"));
        s3.completeMultipartUpload(b -> b.bucket(BUCKET).key(key).uploadId(uploadId).multipartUpload(m -> m.parts(
                CompletedPart.builder().partNumber(1).eTag(part.eTag()).checksumCRC32(part.checksumCRC32()).build())));
        assertThat(get(key)).isEqualTo(data);
    }

    private static String base64(minidrive.objstore.domain.object.ChecksumAlgorithm algorithm, byte[] data) {
        minidrive.objstore.domain.object.ChecksumAlgorithm.Hasher hasher = algorithm.newHasher();
        hasher.update(data, 0, data.length);
        return java.util.Base64.getEncoder().encodeToString(hasher.digest());
    }

    @Test
    void 멀티파트_규칙_위반과_중단() {
        String key = "big/bad.bin";
        String uploadId = s3.createMultipartUpload(b -> b.bucket(BUCKET).key(key)).uploadId();
        String e1 = s3.uploadPart(b -> b.bucket(BUCKET).key(key).uploadId(uploadId).partNumber(1), RequestBody.fromBytes(random(10))).eTag();
        String e2 = s3.uploadPart(b -> b.bucket(BUCKET).key(key).uploadId(uploadId).partNumber(2), RequestBody.fromBytes(random(10))).eTag();
        assertThatThrownBy(() -> s3.completeMultipartUpload(b -> b.bucket(BUCKET).key(key).uploadId(uploadId)
                .multipartUpload(m -> m.parts(CompletedPart.builder().partNumber(1).eTag(e1).build(),
                        CompletedPart.builder().partNumber(2).eTag(e2).build()))))
                .isInstanceOfSatisfying(S3Exception.class,
                        e -> assertThat(e.awsErrorDetails().errorCode()).isEqualTo("EntityTooSmall"));

        // 다른 키로는 같은 uploadId 를 쓸 수 없다
        assertThat(status(() -> s3.listParts(b -> b.bucket(BUCKET).key("big/other").uploadId(uploadId)))).isEqualTo(404);

        s3.abortMultipartUpload(b -> b.bucket(BUCKET).key(key).uploadId(uploadId));
        assertThat(status(() -> s3.listParts(b -> b.bucket(BUCKET).key(key).uploadId(uploadId)))).isEqualTo(404);
    }

    @Test
    void 파트_복사는_원본의_범위를_가리킨다() {
        byte[] source = random(12 * MIB);
        put("copy/large", source);
        String uploadId = s3.createMultipartUpload(b -> b.bucket(BUCKET).key("copy/large-copy")).uploadId();
        List<CompletedPart> parts = new ArrayList<>();
        long[][] ranges = {{0, 6 * MIB - 1}, {6 * MIB, 12 * MIB - 1}};
        for (int i = 0; i < ranges.length; i++) {
            int n = i + 1;
            long[] r = ranges[i];
            String etag = s3.uploadPartCopy(b -> b.sourceBucket(BUCKET).sourceKey("copy/large")
                    .destinationBucket(BUCKET).destinationKey("copy/large-copy").uploadId(uploadId).partNumber(n)
                    .copySourceRange("bytes=%d-%d".formatted(r[0], r[1]))).copyPartResult().eTag();
            parts.add(CompletedPart.builder().partNumber(n).eTag(etag).build());
        }
        s3.completeMultipartUpload(b -> b.bucket(BUCKET).key("copy/large-copy").uploadId(uploadId)
                .multipartUpload(m -> m.parts(parts)));
        assertThat(get("copy/large-copy")).isEqualTo(source);
    }

    @Test
    void presigned_URL_로_받고_서명을_건드리면_거절한다() throws IOException {
        byte[] data = random(2048);
        put("presigned/file", data);
        try (S3Presigner presigner = S3Presigner.builder()
                .endpointOverride(endpoint())
                .region(Region.US_EAST_1)
                .credentialsProvider(StaticCredentialsProvider.create(AwsBasicCredentials.create("test-access", "test-secret")))
                .serviceConfiguration(S3Configuration.builder().pathStyleAccessEnabled(true).build())
                .build()) {
            URL url = presigner.presignGetObject(b -> b.signatureDuration(Duration.ofSeconds(60))
                    .getObjectRequest(g -> g.bucket(BUCKET).key("presigned/file"))).url();

            HttpURLConnection ok = (HttpURLConnection) url.openConnection();
            ok.setRequestProperty("Range", "bytes=0-9");
            assertThat(ok.getResponseCode()).isEqualTo(206);
            try (InputStream in = ok.getInputStream()) {
                assertThat(in.readAllBytes()).isEqualTo(java.util.Arrays.copyOf(data, 10));
            }

            // 서명 첫 글자를 반드시 다른 글자로 바꾼다(늘 '0' 으로 바꾸면 원래 '0' 일 때 16번에 한 번 그대로다)
            String signed = url.toString();
            int at = signed.indexOf("X-Amz-Signature=") + "X-Amz-Signature=".length();
            char flipped = signed.charAt(at) == '0' ? '1' : '0';
            URL tampered = URI.create(signed.substring(0, at) + flipped + signed.substring(at + 1)).toURL();
            HttpURLConnection bad = (HttpURLConnection) tampered.openConnection();
            int code = bad.getResponseCode();
            assertThat(code).isEqualTo(403);
        }
    }

    @Test
    void 비밀키가_틀리거나_익명이면_거절한다() throws IOException {
        S3Client wrong = client("wrong-secret");
        assertThatThrownBy(() -> wrong.headBucket(b -> b.bucket(BUCKET))).isInstanceOfSatisfying(S3Exception.class,
                e -> assertThat(e.statusCode()).isEqualTo(403));
        assertThatThrownBy(() -> wrong.listObjectsV2(b -> b.bucket(BUCKET))).isInstanceOfSatisfying(S3Exception.class,
                e -> assertThat(e.awsErrorDetails().errorCode()).isEqualTo("SignatureDoesNotMatch"));

        HttpURLConnection anonymous = (HttpURLConnection) URI.create(endpoint() + "/" + BUCKET + "?list-type=2").toURL().openConnection();
        assertThat(anonymous.getResponseCode()).isEqualTo(403);

        HttpURLConnection health = (HttpURLConnection) URI.create(endpoint() + "/health").toURL().openConnection();
        assertThat(health.getResponseCode()).isEqualTo(200);
    }
}
