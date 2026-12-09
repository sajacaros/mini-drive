package minidrive.objstore.application.port.in;

public interface UploadExpiryUseCase {

    /** 만료된 멀티파트 업로드를 중단한다. 남은 파트 blob 은 쓰레기 수집이 회수한다. 중단한 수를 돌려준다. */
    int abortExpiredUploads();
}
