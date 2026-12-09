package minidrive.objstore;

import org.springframework.boot.SpringApplication;
import org.springframework.boot.autoconfigure.SpringBootApplication;
import org.springframework.boot.context.properties.ConfigurationPropertiesScan;

/** objstore API 서비스 — S3 호환 요청을 받아 메타데이터(PG)와 데이터 노드를 지휘한다. */
@SpringBootApplication
@ConfigurationPropertiesScan
public class ObjstoreApiApplication {

    public static void main(String[] args) {
        SpringApplication.run(ObjstoreApiApplication.class, args);
    }
}
