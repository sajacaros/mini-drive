package minidrive.objstore.adapter.in.s3.xml;

import java.io.ByteArrayInputStream;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import javax.xml.stream.XMLInputFactory;
import javax.xml.stream.XMLStreamConstants;
import javax.xml.stream.XMLStreamException;
import javax.xml.stream.XMLStreamReader;
import minidrive.objstore.adapter.in.s3.error.S3ErrorCode;
import minidrive.objstore.adapter.in.s3.error.S3Exception;
import minidrive.objstore.adapter.in.s3.request.VersionHeaders;
import minidrive.objstore.application.port.in.ObjectUseCase.DeleteTarget;
import minidrive.objstore.domain.bucket.VersioningStatus;
import minidrive.objstore.domain.multipart.CompletedPart;
import minidrive.objstore.domain.object.ObjectKey;
import minidrive.objstore.domain.multipart.PartNumber;
import minidrive.objstore.domain.object.ETag;

/** S3 요청 본문(XML) 해석. 외부 엔티티·DTD 는 막는다(XXE). */
public final class S3XmlRequests {

    private static final XMLInputFactory FACTORY = newSafeFactory();

    private S3XmlRequests() {
    }

    public record DeleteRequest(boolean quiet, List<DeleteTarget> targets) {
    }

    /** &lt;CompleteMultipartUpload&gt;&lt;Part&gt;&lt;PartNumber/&gt;&lt;ETag/&gt;&lt;/Part&gt;... */
    public static List<CompletedPart> completedParts(byte[] body) {
        List<CompletedPart> parts = new ArrayList<>();
        forEachChild(body, "Part", fields -> {
            String number = fields.get("PartNumber");
            String etag = fields.get("ETag");
            if (number == null || etag == null) {
                throw malformed("Part 에 PartNumber·ETag 가 모두 있어야 한다");
            }
            parts.add(new CompletedPart(new PartNumber(parseInt(number)), ETag.parse(etag)));
        });
        return parts;
    }

    /** &lt;Delete&gt;&lt;Quiet/&gt;&lt;Object&gt;&lt;Key/&gt;&lt;/Object&gt;... */
    public static DeleteRequest deleteRequest(byte[] body) {
        List<DeleteTarget> targets = new ArrayList<>();
        boolean[] quiet = {false};
        forEachChild(body, "Object", fields -> {
            String key = fields.get("Key");
            if (key == null) {
                throw malformed("Object 에 Key 가 없다");
            }
            targets.add(new DeleteTarget(new ObjectKey(key), VersionHeaders.parse(fields.get("VersionId"))));
        }, (name, text) -> {
            if (name.equals("Quiet")) {
                quiet[0] = Boolean.parseBoolean(text.strip());
            }
        });
        return new DeleteRequest(quiet[0], targets);
    }

    /** &lt;VersioningConfiguration&gt;&lt;Status&gt;Enabled|Suspended&lt;/Status&gt;... */
    public static VersioningStatus versioningStatus(byte[] body) {
        String[] status = {null};
        forEachRootField(body, (name, text) -> {
            if (name.equals("Status")) {
                status[0] = text.strip();
            }
        });
        return switch (status[0] == null ? "" : status[0]) {
            case "Enabled" -> VersioningStatus.ENABLED;
            case "Suspended" -> VersioningStatus.SUSPENDED;
            default -> throw malformed("Status 는 Enabled 또는 Suspended 여야 한다");
        };
    }

    private interface ChildHandler {
        void accept(Map<String, String> fields);
    }

    private interface RootFieldHandler {
        void accept(String name, String text);
    }

    /** 루트 바로 아래의 단순 요소만 본다(반복 자식 요소가 없는 문서용). */
    private static void forEachRootField(byte[] body, RootFieldHandler rootField) {
        forEachChild(body, NO_CHILD, fields -> { }, rootField);
    }

    /** XML 요소 이름이 될 수 없는 값 — 어떤 요소도 반복 자식으로 보지 않게 한다. */
    private static final String NO_CHILD = "";

    private static void forEachChild(byte[] body, String childName, ChildHandler handler) {
        forEachChild(body, childName, handler, (name, text) -> { });
    }

    /**
     * 루트 바로 아래 childName 요소마다, 그 안의 단순 요소 이름→텍스트를 모아 handler 에 넘긴다.
     * 루트 바로 아래의 다른 단순 요소는 rootField 로 넘긴다.
     */
    private static void forEachChild(byte[] body, String childName, ChildHandler handler, RootFieldHandler rootField) {
        try {
            XMLStreamReader reader = FACTORY.createXMLStreamReader(new ByteArrayInputStream(body));
            int depth = 0;
            Map<String, String> fields = null;
            String field = null;
            StringBuilder text = new StringBuilder();
            while (reader.hasNext()) {
                switch (reader.next()) {
                    case XMLStreamConstants.START_ELEMENT -> {
                        depth++;
                        String name = reader.getLocalName();
                        if (depth == 2 && name.equals(childName)) {
                            fields = new HashMap<>();
                        } else if (depth == 2 || depth == 3) {
                            field = name;
                            text.setLength(0);
                        }
                    }
                    case XMLStreamConstants.CHARACTERS, XMLStreamConstants.CDATA -> {
                        if (field != null) {
                            text.append(reader.getText());
                        }
                    }
                    case XMLStreamConstants.END_ELEMENT -> {
                        if (depth == 3 && fields != null && field != null) {
                            fields.put(field, text.toString());
                        } else if (depth == 2 && fields != null) {
                            handler.accept(fields);
                            fields = null;
                        } else if (depth == 2 && field != null) {
                            rootField.accept(field, text.toString());
                        }
                        field = null;
                        depth--;
                    }
                    default -> {
                    }
                }
            }
        } catch (XMLStreamException e) {
            throw malformed("XML 을 해석할 수 없다");
        }
    }

    private static int parseInt(String value) {
        try {
            return Integer.parseInt(value.strip());
        } catch (NumberFormatException e) {
            throw malformed("숫자가 아니다: " + value);
        }
    }

    private static S3Exception malformed(String message) {
        return new S3Exception(S3ErrorCode.MALFORMED_XML, message);
    }

    private static XMLInputFactory newSafeFactory() {
        XMLInputFactory factory = XMLInputFactory.newFactory();
        factory.setProperty(XMLInputFactory.SUPPORT_DTD, false);
        factory.setProperty(XMLInputFactory.IS_SUPPORTING_EXTERNAL_ENTITIES, false);
        return factory;
    }
}
