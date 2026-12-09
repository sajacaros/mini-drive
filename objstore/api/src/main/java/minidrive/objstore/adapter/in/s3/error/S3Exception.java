package minidrive.objstore.adapter.in.s3.error;

/** S3 프로토콜 수준의 거절(인증·요청 형식·미지원 기능). 도메인 규칙 위반은 ObjstoreException 이다. */
public class S3Exception extends RuntimeException {

    private final S3ErrorCode code;

    public S3Exception(S3ErrorCode code, String message) {
        super(message);
        this.code = code;
    }

    public S3ErrorCode code() {
        return code;
    }
}
