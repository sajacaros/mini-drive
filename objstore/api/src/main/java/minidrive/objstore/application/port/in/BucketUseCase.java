package minidrive.objstore.application.port.in;

import minidrive.objstore.domain.bucket.BucketName;

public interface BucketUseCase {

    void create(BucketName name);

    /** 없을 때만 만든다. 기동 시 기본 버킷 준비용. */
    void createIfMissing(BucketName name);

    boolean exists(BucketName name);
}
