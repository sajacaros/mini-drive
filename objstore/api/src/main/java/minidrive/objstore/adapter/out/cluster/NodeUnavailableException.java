package minidrive.objstore.adapter.out.cluster;

import java.util.List;

/**
 * 노드 하나에 닿지 못했거나 노드가 실패로 답했다. 라우팅은 다른 구성원으로 넘어간다.
 * failedNodes 는 닿지 못한 것으로 확인된 노드 주소다 — 배치 서비스에 알려 쓰기 배정에서 뺀다.
 */
class NodeUnavailableException extends RuntimeException {

    private final List<String> failedNodes;

    NodeUnavailableException(String message, Throwable cause) {
        this(message, cause, List.of());
    }

    NodeUnavailableException(String message, Throwable cause, List<String> failedNodes) {
        super(message, cause);
        this.failedNodes = List.copyOf(failedNodes);
    }

    List<String> failedNodes() {
        return failedNodes;
    }
}
