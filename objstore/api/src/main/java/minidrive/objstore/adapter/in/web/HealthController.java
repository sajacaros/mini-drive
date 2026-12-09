package minidrive.objstore.adapter.in.web;

import java.sql.Connection;
import java.sql.SQLException;
import java.util.Map;
import javax.sql.DataSource;
import minidrive.objstore.application.port.out.BlobStore;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.RestController;

/** compose healthcheck 용. 메타데이터 DB 와 데이터 노드가 모두 살아 있어야 200 이다. 인증 없음. */
@RestController
class HealthController {

    private final DataSource dataSource;
    private final BlobStore blobStore;

    HealthController(DataSource dataSource, BlobStore blobStore) {
        this.dataSource = dataSource;
        this.blobStore = blobStore;
    }

    @GetMapping(path = "/health", params = "!list-type")
    ResponseEntity<Map<String, String>> health() {
        boolean database = databaseAvailable();
        boolean datanode = blobStore.isAvailable();
        HttpStatus status = database && datanode ? HttpStatus.OK : HttpStatus.SERVICE_UNAVAILABLE;
        return ResponseEntity.status(status).body(Map.of(
                "database", database ? "ok" : "down",
                "datanode", datanode ? "ok" : "down"));
    }

    private boolean databaseAvailable() {
        try (Connection connection = dataSource.getConnection()) {
            return connection.isValid(2);
        } catch (SQLException e) {
            return false;
        }
    }
}
