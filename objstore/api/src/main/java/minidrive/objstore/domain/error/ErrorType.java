package minidrive.objstore.domain.error;

/**
 * 도메인이 거절하는 이유. S3 오류 코드·HTTP 상태로 바꾸는 일은 인바운드 어댑터가 맡는다.
 */
public enum ErrorType {
    INVALID_BUCKET_NAME,
    BUCKET_NOT_FOUND,
    BUCKET_ALREADY_EXISTS,
    INVALID_KEY,
    OBJECT_NOT_FOUND,
    /** 최신 버전이 삭제 표시다(객체가 지워진 것으로 보인다). */
    OBJECT_DELETED,
    VERSION_NOT_FOUND,
    /** 요청한 버전이 삭제 표시라 데이터가 없다. */
    VERSION_IS_DELETE_MARKER,
    UPLOAD_NOT_FOUND,
    INVALID_PART,
    INVALID_PART_ORDER,
    PART_TOO_SMALL,
    INVALID_PART_NUMBER,
    RANGE_NOT_SATISFIABLE,
    ENTITY_TOO_LARGE,
    INCOMPLETE_BODY,
    CONTENT_MD5_MISMATCH,
    CONTENT_SHA256_MISMATCH,
    /** S3 추가 체크섬(x-amz-checksum-*)이 본문과 다르다. */
    CHECKSUM_MISMATCH,
    INVALID_ARGUMENT,
    STORAGE_UNAVAILABLE
}
