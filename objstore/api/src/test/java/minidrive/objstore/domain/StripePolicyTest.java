package minidrive.objstore.domain;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import minidrive.objstore.domain.object.StripePolicy;
import org.junit.jupiter.api.Test;

class StripePolicyTest {

    @Test
    void 데이터_노드_검증_상한을_넘는_스트라이프는_만들_수_없다() {
        assertThat(new StripePolicy(StripePolicy.DATANODE_VERIFY_MAX).size()).isEqualTo(16L << 20);
        assertThatThrownBy(() -> new StripePolicy(StripePolicy.DATANODE_VERIFY_MAX + 1))
                .isInstanceOf(IllegalArgumentException.class).hasMessageContaining("검증 상한");
        assertThatThrownBy(() -> new StripePolicy(StripePolicy.MIN_SIZE - 1)).isInstanceOf(IllegalArgumentException.class);
        assertThat(StripePolicy.defaults().size()).isEqualTo(8L << 20);
    }
}
