package minidrive.objstore.adapter.in.s3.xml;

import java.time.Instant;
import java.time.ZoneOffset;
import java.time.format.DateTimeFormatter;

/** S3 가 쓰는 두 가지 시각 표기. */
public final class S3Time {

    private static final DateTimeFormatter XML = DateTimeFormatter.ofPattern("yyyy-MM-dd'T'HH:mm:ss.SSS'Z'")
            .withZone(ZoneOffset.UTC);

    private S3Time() {
    }

    /** XML 본문용(ISO 8601, 밀리초). */
    public static String xml(Instant instant) {
        return XML.format(instant);
    }

    /** HTTP 헤더용(RFC 1123, 초 단위). */
    public static String http(Instant instant) {
        return DateTimeFormatter.RFC_1123_DATE_TIME.format(instant.atOffset(ZoneOffset.UTC));
    }
}
