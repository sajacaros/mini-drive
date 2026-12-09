package minidrive.objstore.adapter.in.s3;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import java.net.URI;
import java.util.ArrayList;
import java.util.List;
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
import software.amazon.awssdk.core.checksums.RequestChecksumCalculation;
import software.amazon.awssdk.core.checksums.ResponseChecksumValidation;
import software.amazon.awssdk.core.sync.RequestBody;
import software.amazon.awssdk.http.urlconnection.UrlConnectionHttpClient;
import software.amazon.awssdk.regions.Region;
import software.amazon.awssdk.services.s3.S3Client;
import software.amazon.awssdk.services.s3.S3Configuration;
import software.amazon.awssdk.services.s3.model.BucketVersioningStatus;
import software.amazon.awssdk.services.s3.model.DeleteMarkerEntry;
import software.amazon.awssdk.services.s3.model.DeleteObjectResponse;
import software.amazon.awssdk.services.s3.model.ListObjectVersionsResponse;
import software.amazon.awssdk.services.s3.model.ObjectIdentifier;
import software.amazon.awssdk.services.s3.model.ObjectVersion;
import software.amazon.awssdk.services.s3.model.S3Exception;
import software.amazon.awssdk.services.s3.model.S3Object;

/** 버전 관리(spec 9.6절)를 실제 S3 클라이언트로 끝까지 따라간다. 버킷마다 테스트 하나. */
@SpringBootTest(
        webEnvironment = SpringBootTest.WebEnvironment.RANDOM_PORT,
        properties = {
                "objstore.credentials.access-key=test-access",
                "objstore.credentials.secret-key=test-secret",
        })
@Import({TestcontainersConfiguration.class, S3VersioningIntegrationTest.BlobStoreConfig.class})
class S3VersioningIntegrationTest {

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

    private S3Client s3;

    @BeforeEach
    void client() {
        s3 = S3Client.builder()
                .endpointOverride(URI.create("http://localhost:" + port))
                .region(Region.US_EAST_1)
                .credentialsProvider(StaticCredentialsProvider.create(AwsBasicCredentials.create("test-access", "test-secret")))
                .serviceConfiguration(S3Configuration.builder().pathStyleAccessEnabled(true).chunkedEncodingEnabled(false).build())
                .requestChecksumCalculation(RequestChecksumCalculation.WHEN_REQUIRED)
                .responseChecksumValidation(ResponseChecksumValidation.WHEN_REQUIRED)
                .httpClient(UrlConnectionHttpClient.create())
                .build();
    }

    private String versionedBucket(String name) {
        s3.createBucket(b -> b.bucket(name));
        s3.putBucketVersioning(b -> b.bucket(name).versioningConfiguration(v -> v.status(BucketVersioningStatus.ENABLED)));
        return name;
    }

    private String put(String bucket, String key, String content) {
        return s3.putObject(b -> b.bucket(bucket).key(key), RequestBody.fromString(content)).versionId();
    }

    private String get(String bucket, String key, String versionId) {
        return s3.getObjectAsBytes(b -> b.bucket(bucket).key(key).versionId(versionId)).asUtf8String();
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
    void 버전_설정을_읽고_바꾼다() {
        s3.createBucket(b -> b.bucket("cfg"));
        assertThat(s3.getBucketVersioning(b -> b.bucket("cfg")).status()).isNull();
        s3.putBucketVersioning(b -> b.bucket("cfg").versioningConfiguration(v -> v.status(BucketVersioningStatus.ENABLED)));
        assertThat(s3.getBucketVersioning(b -> b.bucket("cfg")).status()).isEqualTo(BucketVersioningStatus.ENABLED);
        s3.putBucketVersioning(b -> b.bucket("cfg").versioningConfiguration(v -> v.status(BucketVersioningStatus.SUSPENDED)));
        assertThat(s3.getBucketVersioning(b -> b.bucket("cfg")).status()).isEqualTo(BucketVersioningStatus.SUSPENDED);
    }

    @Test
    void 켜진_버킷은_덮어써도_옛_버전이_남는다() {
        String bucket = versionedBucket("history");
        String v1 = put(bucket, "doc", "one");
        String v2 = put(bucket, "doc", "two");
        assertThat(v1).isNotEqualTo(v2).isNotEqualTo("null");

        assertThat(get(bucket, "doc", null)).isEqualTo("two");
        assertThat(get(bucket, "doc", v1)).isEqualTo("one");
        assertThat(s3.headObject(b -> b.bucket(bucket).key("doc")).versionId()).isEqualTo(v2);

        ListObjectVersionsResponse versions = s3.listObjectVersions(b -> b.bucket(bucket));
        assertThat(versions.versions()).extracting(ObjectVersion::versionId).containsExactly(v2, v1); // 최신순
        assertThat(versions.versions()).extracting(ObjectVersion::isLatest).containsExactly(true, false);
        assertThat(s3.listObjectsV2(b -> b.bucket(bucket)).contents()).extracting(S3Object::key).containsExactly("doc");
    }

    @Test
    void 삭제는_삭제_표시를_남기고_그걸_지우면_되살아난다() {
        String bucket = versionedBucket("marker");
        String v1 = put(bucket, "doc", "one");

        DeleteObjectResponse deleted = s3.deleteObject(b -> b.bucket(bucket).key("doc"));
        assertThat(deleted.deleteMarker()).isTrue();
        String marker = deleted.versionId();

        assertThatThrownBy(() -> get(bucket, "doc", null)).isInstanceOfSatisfying(S3Exception.class, e -> {
            assertThat(e.statusCode()).isEqualTo(404);
            assertThat(e.awsErrorDetails().sdkHttpResponse().firstMatchingHeader("x-amz-delete-marker")).hasValue("true");
        });
        assertThat(status(() -> get(bucket, "doc", marker))).as("삭제 표시를 버전으로 GET").isEqualTo(405);
        assertThat(get(bucket, "doc", v1)).as("옛 버전은 그대로").isEqualTo("one");
        assertThat(s3.listObjectsV2(b -> b.bucket(bucket)).contents()).isEmpty();
        assertThat(s3.listObjectVersions(b -> b.bucket(bucket)).deleteMarkers())
                .extracting(DeleteMarkerEntry::versionId, DeleteMarkerEntry::isLatest).containsExactly(
                        org.assertj.core.groups.Tuple.tuple(marker, true));

        DeleteObjectResponse undelete = s3.deleteObject(b -> b.bucket(bucket).key("doc").versionId(marker));
        assertThat(undelete.deleteMarker()).isTrue();
        assertThat(get(bucket, "doc", null)).as("되살아남").isEqualTo("one");
    }

    @Test
    void 버전을_지정한_삭제는_영구_삭제이고_최신이면_앞_버전이_최신이_된다() {
        String bucket = versionedBucket("permanent");
        String v1 = put(bucket, "doc", "one");
        String v2 = put(bucket, "doc", "two");
        s3.deleteObject(b -> b.bucket(bucket).key("doc").versionId(v2));

        assertThat(get(bucket, "doc", null)).isEqualTo("one");
        assertThat(status(() -> get(bucket, "doc", v2))).isEqualTo(404);
        assertThat(s3.listObjectVersions(b -> b.bucket(bucket)).versions())
                .extracting(ObjectVersion::versionId, ObjectVersion::isLatest)
                .containsExactly(org.assertj.core.groups.Tuple.tuple(v1, true));
    }

    @Test
    void 일시_중지하면_null_버전만_바뀌고_옛_버전은_남는다() {
        String bucket = versionedBucket("suspend");
        String v1 = put(bucket, "doc", "one");
        s3.putBucketVersioning(b -> b.bucket(bucket).versioningConfiguration(v -> v.status(BucketVersioningStatus.SUSPENDED)));
        put(bucket, "doc", "two");
        put(bucket, "doc", "three"); // null 버전을 바꾼다

        assertThat(get(bucket, "doc", null)).isEqualTo("three");
        assertThat(s3.listObjectVersions(b -> b.bucket(bucket)).versions())
                .extracting(ObjectVersion::versionId).containsExactly("null", v1);
    }

    @Test
    void 버전_목록을_marker_로_이어_읽고_여러_버전을_한_번에_지운다() {
        String bucket = versionedBucket("paging");
        List<String> expected = new ArrayList<>();
        for (String key : List.of("a", "b")) {
            List<String> ids = new ArrayList<>();
            for (int i = 0; i < 3; i++) {
                ids.add(put(bucket, key, key + i));
            }
            expected.addAll(ids.reversed());
        }
        List<String> seen = new ArrayList<>();
        s3.listObjectVersionsPaginator(b -> b.bucket(bucket).maxKeys(2))
                .forEach(page -> page.versions().forEach(v -> seen.add(v.versionId())));
        assertThat(seen).isEqualTo(expected);

        var result = s3.deleteObjects(b -> b.bucket(bucket).delete(d -> d.objects(
                ObjectIdentifier.builder().key("a").versionId(expected.get(0)).build(),
                ObjectIdentifier.builder().key("b").build())));
        assertThat(result.errors()).isEmpty();
        assertThat(result.deleted()).anySatisfy(d -> assertThat(d.deleteMarker()).isTrue());
        assertThat(get(bucket, "a", null)).isEqualTo("a1");
        assertThat(status(() -> get(bucket, "b", null))).isEqualTo(404);
    }

    @Test
    void 옛_버전을_원본으로_복사한다() {
        String bucket = versionedBucket("copy-version");
        String v1 = put(bucket, "src", "old");
        put(bucket, "src", "new");
        var copied = s3.copyObject(b -> b.sourceBucket(bucket).sourceKey("src").sourceVersionId(v1)
                .destinationBucket(bucket).destinationKey("dst"));
        assertThat(copied.copySourceVersionId()).isEqualTo(v1);
        assertThat(get(bucket, "dst", null)).isEqualTo("old");
    }
}
