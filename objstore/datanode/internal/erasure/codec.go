package erasure

import (
	"errors"
	"fmt"
)

// Codec 은 k 데이터 + m 패리티 리드-솔로몬 부호다. 메서드는 동시에 불러도 된다(상태를 바꾸지 않는다).
type Codec struct {
	k, m int
	// rows 는 부호 행렬 [I_k; C] 의 k+m 행이다. 조각 i = Σ_j rows[i][j]·데이터_j
	rows [][]byte
}

var ErrTooFewShards = errors.New("복원에 필요한 조각이 모자라다")

// New 는 k+m ≤ 256 인 부호를 만든다.
func New(k, m int) (*Codec, error) {
	if k <= 0 || m <= 0 || k+m > 256 {
		return nil, fmt.Errorf("k=%d m=%d 는 쓸 수 없다", k, m)
	}
	rows := make([][]byte, k+m)
	for i := 0; i < k; i++ {
		rows[i] = make([]byte, k)
		rows[i][i] = 1
	}
	// 코시 행렬 C[i][j] = 1 / (x_i + y_j), x_i = k+i, y_j = j (서로 다른 원소라 분모가 0 이 아니다)
	for i := 0; i < m; i++ {
		rows[k+i] = make([]byte, k)
		for j := 0; j < k; j++ {
			rows[k+i][j] = gfInv(byte(k+i) ^ byte(j))
		}
	}
	return &Codec{k: k, m: m, rows: rows}, nil
}

func (c *Codec) DataShards() int   { return c.k }
func (c *Codec) ParityShards() int { return c.m }
func (c *Codec) TotalShards() int  { return c.k + c.m }

// Encode 는 같은 길이의 데이터 조각 k 개로 패리티 m 개를 parity 에 채운다(parity[i] 도 같은 길이).
func (c *Codec) Encode(data, parity [][]byte) {
	for i := 0; i < c.m; i++ {
		combine(parity[i], c.rows[c.k+i], data)
	}
}

// Reconstruct 는 shards(k+m 개, 같은 길이)에서 present 가 false 인 조각을 채운다. 적어도 k 개가 있어야 한다.
// 빠진 조각의 버퍼는 호출자가 마련해 둔다(길이만 맞으면 내용은 상관없다).
func (c *Codec) Reconstruct(shards [][]byte, present []bool) error {
	var have []int
	for i := 0; i < c.k+c.m && len(have) < c.k; i++ {
		if present[i] {
			have = append(have, i)
		}
	}
	if len(have) < c.k {
		return ErrTooFewShards
	}
	missingData := false
	for i := 0; i < c.k; i++ {
		if !present[i] {
			missingData = true
		}
	}
	if missingData {
		// 가진 k 조각 = M·데이터 (M 은 그 조각들의 부호 행) → 데이터 = M⁻¹·가진 조각
		sub := make([][]byte, c.k)
		inputs := make([][]byte, c.k)
		for r, i := range have {
			sub[r] = c.rows[i]
			inputs[r] = shards[i]
		}
		inv, ok := invert(sub)
		if !ok {
			return errors.New("부호 행렬의 부분행렬이 가역이 아니다(코시 행렬이면 일어날 수 없다)")
		}
		for i := 0; i < c.k; i++ {
			if !present[i] {
				combine(shards[i], inv[i], inputs)
			}
		}
	}
	for i := c.k; i < c.k+c.m; i++ {
		if !present[i] {
			combine(shards[i], c.rows[i], shards[:c.k])
		}
	}
	return nil
}

// combine 은 out = Σ_j coef[j]·inputs[j] (바이트마다, GF(2⁸)).
func combine(out []byte, coef []byte, inputs [][]byte) {
	clear(out)
	for j, in := range inputs {
		if coef[j] == 0 {
			continue
		}
		t := mulTable(coef[j])
		for p, b := range in {
			out[p] ^= t[b]
		}
	}
}
