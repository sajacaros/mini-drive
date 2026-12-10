package minidrive.objstore.adapter.out.cluster;

import java.util.List;

/**
 * 노드 하나에 닿지 못했거나 노드가 실패로 답했다. 라우팅은 다른 구성원으로 넘어간다.
 * failedNodes 는 닿지 못한 것으로 확인된 노드 주소다 — 배치 서비스에 알려 쓰기 배정에서 뺀다.
 */
class NodeUnavailableException extends RuntimeException {

    private final List<String> failedNodes;
    private final int status;
    private final boolean corrupt;

    NodeUnavailableException(String message, Throwable cause) {
        this(message, cause, List.of());
    }

    NodeUnavailableException(String message, Throwable cause, List<String> failedNodes) {
        this(message, cause, failedNodes, 0, false);
    }

    /** status: 노드가 HTTP 로 답한 실패 상태(닿기는 했다). 닿지 못했으면 0. */
    NodeUnavailableException(String message, int status) {
        this(message, null, List.of(), status, false);
    }

    private NodeUnavailableException(String message, Throwable cause, List<String> failedNodes, int status, boolean corrupt) {
        super(message, cause);
        this.failedNodes = List.copyOf(failedNodes);
        this.status = status;
        this.corrupt = corrupt;
    }

    /** 노드가 "내 사본(조각)이 손상됐다"고 답했다(X-Objstore-Corrupt, spec 3.5절). 노드는 살아 있다. */
    static NodeUnavailableException corrupt(String message, int status) {
        return new NodeUnavailableException(message, null, List.of(), status, true);
    }

    int status() {
        return status;
    }

    boolean corrupt() {
        return corrupt;
    }

    List<String> failedNodes() {
        return failedNodes;
    }
}
