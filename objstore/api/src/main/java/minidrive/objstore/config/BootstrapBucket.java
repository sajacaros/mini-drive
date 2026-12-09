package minidrive.objstore.config;

import minidrive.objstore.application.port.in.BucketUseCase;
import minidrive.objstore.domain.bucket.BucketName;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.boot.ApplicationArguments;
import org.springframework.boot.ApplicationRunner;
import org.springframework.stereotype.Component;

/** 기동할 때 기본 버킷을 준비한다(RustFS 때 objectStorage-init 이 하던 일). */
@Component
class BootstrapBucket implements ApplicationRunner {

    private static final Logger log = LoggerFactory.getLogger(BootstrapBucket.class);

    private final BucketUseCase buckets;
    private final ObjstoreProperties properties;

    BootstrapBucket(BucketUseCase buckets, ObjstoreProperties properties) {
        this.buckets = buckets;
        this.properties = properties;
    }

    @Override
    public void run(ApplicationArguments args) {
        String name = properties.bootstrapBucket();
        if (name == null || name.isBlank()) {
            return;
        }
        buckets.createIfMissing(new BucketName(name));
        log.info("기본 버킷 준비 완료: {}", name);
    }
}
