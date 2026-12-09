package minidrive.objstore.domain.error;

/** 도메인 규칙 위반. 어떤 규칙인지는 {@link ErrorType} 이 말한다. */
public class ObjstoreException extends RuntimeException {

    private final ErrorType type;

    public ObjstoreException(ErrorType type, String message) {
        super(message);
        this.type = type;
    }

    public ObjstoreException(ErrorType type, String message, Throwable cause) {
        super(message, cause);
        this.type = type;
    }

    public ErrorType type() {
        return type;
    }
}
