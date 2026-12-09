package minidrive.objstore.application.service;

import java.io.IOException;
import java.io.InputStream;
import java.util.Iterator;
import java.util.function.Function;
import minidrive.objstore.domain.object.Segment;
import minidrive.objstore.domain.object.Segments;

/**
 * 세그먼트들을 하나의 스트림으로 잇는다. 첫 세그먼트는 만들 때 바로 열고(저장소 오류를 응답 헤더를 쓰기 전에
 * 드러내려고), 나머지는 읽을 차례가 되어서야 연다 — 데이터 노드 연결을 필요한 만큼만, 한 번에 하나씩 쓴다.
 * (JDK 의 SequenceInputStream 은 close 때 남은 스트림을 모두 열어서 닫으므로 쓰지 않는다.)
 */
final class SegmentedInputStream extends InputStream {

    private final Iterator<Segment> remaining;
    private final Function<Segment, InputStream> opener;
    private InputStream current;

    SegmentedInputStream(Segments segments, Function<Segment, InputStream> opener) {
        this.remaining = segments.items().iterator();
        this.opener = opener;
        if (remaining.hasNext()) {
            current = opener.apply(remaining.next());
        }
    }

    @Override
    public int read() throws IOException {
        byte[] one = new byte[1];
        int n = read(one, 0, 1);
        return n < 0 ? -1 : one[0] & 0xff;
    }

    @Override
    public int read(byte[] buffer, int offset, int length) throws IOException {
        if (length == 0) {
            return 0;
        }
        while (true) {
            if (current == null) {
                if (!remaining.hasNext()) {
                    return -1;
                }
                current = opener.apply(remaining.next());
            }
            int n = current.read(buffer, offset, length);
            if (n >= 0) {
                return n;
            }
            current.close();
            current = null;
        }
    }

    @Override
    public void close() throws IOException {
        if (current != null) {
            current.close();
            current = null;
        }
    }
}
