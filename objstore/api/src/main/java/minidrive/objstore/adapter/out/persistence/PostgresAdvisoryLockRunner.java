package minidrive.objstore.adapter.out.persistence;

import java.sql.Connection;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.util.Optional;
import java.util.function.Supplier;
import javax.sql.DataSource;
import minidrive.objstore.application.port.out.ExclusiveRunner;
import org.springframework.stereotype.Component;

/**
 * PG 세션 advisory lock 으로 여러 인스턴스 중 하나만 작업을 돌린다. 작업 동안 연결 하나를 붙잡아 두지만
 * 트랜잭션은 열지 않는다 — 작업 안의 저장소 호출은 각자 짧은 트랜잭션을 쓴다.
 */
@Component
class PostgresAdvisoryLockRunner implements ExclusiveRunner {

    private final DataSource dataSource;

    PostgresAdvisoryLockRunner(DataSource dataSource) {
        this.dataSource = dataSource;
    }

    @Override
    public <T> Optional<T> runExclusively(String name, Supplier<T> task) {
        try (Connection connection = dataSource.getConnection()) {
            if (!call(connection, "select pg_try_advisory_lock(hashtext(?))", name)) {
                return Optional.empty();
            }
            try {
                return Optional.ofNullable(task.get());
            } finally {
                call(connection, "select pg_advisory_unlock(hashtext(?))", name);
            }
        } catch (SQLException e) {
            throw new IllegalStateException("advisory lock 실패: " + name, e);
        }
    }

    private static boolean call(Connection connection, String sql, String name) throws SQLException {
        try (PreparedStatement statement = connection.prepareStatement(sql)) {
            statement.setString(1, name);
            try (ResultSet result = statement.executeQuery()) {
                result.next();
                return result.getBoolean(1);
            }
        }
    }
}
