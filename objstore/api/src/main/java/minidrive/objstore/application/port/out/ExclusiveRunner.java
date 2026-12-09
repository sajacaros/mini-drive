package minidrive.objstore.application.port.out;

import java.util.Optional;
import java.util.function.Supplier;

/** 여러 API 인스턴스 중 하나만 작업을 돌리게 한다. 이미 누가 돌고 있으면 기다리지 않고 빈 값을 준다. */
public interface ExclusiveRunner {

    <T> Optional<T> runExclusively(String name, Supplier<T> task);
}
