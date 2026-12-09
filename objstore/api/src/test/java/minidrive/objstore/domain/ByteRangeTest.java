package minidrive.objstore.domain;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import minidrive.objstore.domain.error.ErrorType;
import minidrive.objstore.domain.error.ObjstoreException;
import minidrive.objstore.domain.object.ByteRange;
import minidrive.objstore.domain.object.ResolvedRange;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.CsvSource;
import org.junit.jupiter.params.provider.ValueSource;

class ByteRangeTest {

    @ParameterizedTest
    @CsvSource({
            "bytes=0-99,     0,   100",
            "bytes=990-,     990, 1000",
            "bytes=-10,      990, 1000",
            "bytes=-5000,    0,   1000",
            "bytes=500-9999, 500, 1000",
    })
    void 단일_범위를_객체_크기에_맞춘다(String header, long start, long end) {
        ResolvedRange range = ByteRange.parse(header).orElseThrow().resolve(1000);
        assertThat(range).isEqualTo(new ResolvedRange(start, end, 1000));
    }

    @ParameterizedTest
    @ValueSource(strings = {"bytes=0-1,5-6", "items=0-1", "bytes=abc", "bytes=9-3", "garbage"})
    void 해석할_수_없는_형식은_무시한다(String header) {
        assertThat(ByteRange.parse(header)).isEmpty();
    }

    @ParameterizedTest
    @ValueSource(strings = {"bytes=1000-", "bytes=-0"})
    void 만족할_수_없는_범위는_거절한다(String header) {
        ByteRange range = ByteRange.parse(header).orElseThrow();
        assertThatThrownBy(() -> range.resolve(1000))
                .isInstanceOfSatisfying(ObjstoreException.class,
                        e -> assertThat(e.type()).isEqualTo(ErrorType.RANGE_NOT_SATISFIABLE));
    }

    @Test
    void 빈_객체에는_어떤_범위도_만족하지_않는다() {
        assertThatThrownBy(() -> ByteRange.parse("bytes=0-").orElseThrow().resolve(0))
                .isInstanceOf(ObjstoreException.class);
    }
}
