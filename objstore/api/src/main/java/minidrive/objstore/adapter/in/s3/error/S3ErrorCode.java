package minidrive.objstore.adapter.in.s3.error;

import minidrive.objstore.domain.error.ErrorType;
import org.springframework.http.HttpStatus;

/** S3 오류 코드와 HTTP 상태. 클라이언트(boto3 등)는 이 코드 문자열로 오류를 가른다. */
public enum S3ErrorCode {
    ACCESS_DENIED("AccessDenied", HttpStatus.FORBIDDEN),
    AUTHORIZATION_HEADER_MALFORMED("AuthorizationHeaderMalformed", HttpStatus.BAD_REQUEST),
    AUTHORIZATION_QUERY_PARAMETERS_ERROR("AuthorizationQueryParametersError", HttpStatus.BAD_REQUEST),
    BAD_DIGEST("BadDigest", HttpStatus.BAD_REQUEST),
    BUCKET_ALREADY_OWNED_BY_YOU("BucketAlreadyOwnedByYou", HttpStatus.CONFLICT),
    ENTITY_TOO_LARGE("EntityTooLarge", HttpStatus.BAD_REQUEST),
    ENTITY_TOO_SMALL("EntityTooSmall", HttpStatus.BAD_REQUEST),
    INCOMPLETE_BODY("IncompleteBody", HttpStatus.BAD_REQUEST),
    INTERNAL_ERROR("InternalError", HttpStatus.INTERNAL_SERVER_ERROR),
    INVALID_ACCESS_KEY_ID("InvalidAccessKeyId", HttpStatus.FORBIDDEN),
    INVALID_ARGUMENT("InvalidArgument", HttpStatus.BAD_REQUEST),
    INVALID_BUCKET_NAME("InvalidBucketName", HttpStatus.BAD_REQUEST),
    INVALID_PART("InvalidPart", HttpStatus.BAD_REQUEST),
    INVALID_PART_ORDER("InvalidPartOrder", HttpStatus.BAD_REQUEST),
    INVALID_RANGE("InvalidRange", HttpStatus.REQUESTED_RANGE_NOT_SATISFIABLE),
    INVALID_REQUEST("InvalidRequest", HttpStatus.BAD_REQUEST),
    KEY_TOO_LONG("KeyTooLongError", HttpStatus.BAD_REQUEST),
    MALFORMED_XML("MalformedXML", HttpStatus.BAD_REQUEST),
    METHOD_NOT_ALLOWED("MethodNotAllowed", HttpStatus.METHOD_NOT_ALLOWED),
    MISSING_CONTENT_LENGTH("MissingContentLength", HttpStatus.LENGTH_REQUIRED),
    NO_SUCH_BUCKET("NoSuchBucket", HttpStatus.NOT_FOUND),
    NO_SUCH_KEY("NoSuchKey", HttpStatus.NOT_FOUND),
    NO_SUCH_UPLOAD("NoSuchUpload", HttpStatus.NOT_FOUND),
    NO_SUCH_VERSION("NoSuchVersion", HttpStatus.NOT_FOUND),
    NOT_IMPLEMENTED("NotImplemented", HttpStatus.NOT_IMPLEMENTED),
    PRECONDITION_FAILED("PreconditionFailed", HttpStatus.PRECONDITION_FAILED),
    REQUEST_TIME_TOO_SKEWED("RequestTimeTooSkewed", HttpStatus.FORBIDDEN),
    SERVICE_UNAVAILABLE("ServiceUnavailable", HttpStatus.SERVICE_UNAVAILABLE),
    SIGNATURE_DOES_NOT_MATCH("SignatureDoesNotMatch", HttpStatus.FORBIDDEN),
    X_AMZ_CONTENT_SHA256_MISMATCH("XAmzContentSHA256Mismatch", HttpStatus.BAD_REQUEST);

    private final String code;
    private final HttpStatus status;

    S3ErrorCode(String code, HttpStatus status) {
        this.code = code;
        this.status = status;
    }

    public String code() {
        return code;
    }

    public HttpStatus status() {
        return status;
    }

    /** 도메인 오류를 S3 오류로. switch 가 모든 경우를 다루는지 컴파일러가 확인한다. */
    public static S3ErrorCode of(ErrorType type) {
        return switch (type) {
            case INVALID_BUCKET_NAME -> INVALID_BUCKET_NAME;
            case BUCKET_NOT_FOUND -> NO_SUCH_BUCKET;
            case BUCKET_ALREADY_EXISTS -> BUCKET_ALREADY_OWNED_BY_YOU;
            case INVALID_KEY -> KEY_TOO_LONG;
            case OBJECT_NOT_FOUND, OBJECT_DELETED -> NO_SUCH_KEY;
            case VERSION_NOT_FOUND -> NO_SUCH_VERSION;
            case VERSION_IS_DELETE_MARKER -> METHOD_NOT_ALLOWED;
            case UPLOAD_NOT_FOUND -> NO_SUCH_UPLOAD;
            case INVALID_PART -> INVALID_PART;
            case INVALID_PART_ORDER -> INVALID_PART_ORDER;
            case PART_TOO_SMALL -> ENTITY_TOO_SMALL;
            case INVALID_PART_NUMBER, INVALID_ARGUMENT -> INVALID_ARGUMENT;
            case RANGE_NOT_SATISFIABLE -> INVALID_RANGE;
            case ENTITY_TOO_LARGE -> ENTITY_TOO_LARGE;
            case INCOMPLETE_BODY -> INCOMPLETE_BODY;
            case CONTENT_MD5_MISMATCH, CHECKSUM_MISMATCH -> BAD_DIGEST;
            case CONTENT_SHA256_MISMATCH -> X_AMZ_CONTENT_SHA256_MISMATCH;
            case STORAGE_UNAVAILABLE -> SERVICE_UNAVAILABLE;
        };
    }
}
