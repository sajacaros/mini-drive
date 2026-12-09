package minidrive.objstore.domain;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import java.time.Instant;
import minidrive.objstore.domain.bucket.VersioningStatus;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.object.ObjectLocator;
import minidrive.objstore.domain.object.VersionId;
import minidrive.objstore.domain.object.VersioningRules;
import org.junit.jupiter.api.Test;

class VersioningRulesTest {

    private final ObjectLocator key = ObjectLocator.of("bucket", "key");

    @Test
    void 쓰기는_켜져_있을_때만_새_버전을_만든다() {
        assertThat(VersioningRules.versionForWrite(VersioningStatus.UNVERSIONED)).isEqualTo(VersionId.NULL);
        assertThat(VersioningRules.versionForWrite(VersioningStatus.SUSPENDED)).isEqualTo(VersionId.NULL);
        VersionId a = VersioningRules.versionForWrite(VersioningStatus.ENABLED);
        VersionId b = VersioningRules.versionForWrite(VersioningStatus.ENABLED);
        assertThat(a.isNull()).isFalse();
        assertThat(a).isNotEqualTo(b);
    }

    @Test
    void 삭제는_상태에_따라_그냥_지우거나_삭제_표시를_남긴다() {
        assertThat(VersioningRules.markerForDelete(VersioningStatus.UNVERSIONED, key, Instant.EPOCH)).isEmpty();
        assertThat(VersioningRules.markerForDelete(VersioningStatus.ENABLED, key, Instant.EPOCH).orElseThrow()
                .versionId().isNull()).isFalse();
        assertThat(VersioningRules.markerForDelete(VersioningStatus.SUSPENDED, key, Instant.EPOCH).orElseThrow()
                .versionId()).isEqualTo(VersionId.NULL);
    }

    @Test
    void 한_번_켜면_꺼짐으로_돌아갈_수_없다() {
        assertThat(VersioningStatus.UNVERSIONED.changeTo(VersioningStatus.ENABLED)).isEqualTo(VersioningStatus.ENABLED);
        assertThat(VersioningStatus.ENABLED.changeTo(VersioningStatus.SUSPENDED)).isEqualTo(VersioningStatus.SUSPENDED);
        assertThatThrownBy(() -> VersioningStatus.ENABLED.changeTo(VersioningStatus.UNVERSIONED))
                .isInstanceOf(ObjstoreException.class);
    }
}
