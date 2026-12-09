package minidrive.objstore.domain.object;

import minidrive.objstore.domain.bucket.BucketName;

/** 버킷 + 키. 객체의 주소다. */
public record ObjectLocator(BucketName bucket, ObjectKey key) {

    public static ObjectLocator of(String bucket, String key) {
        return new ObjectLocator(new BucketName(bucket), new ObjectKey(key));
    }

    @Override
    public String toString() {
        return bucket + "/" + key;
    }
}
