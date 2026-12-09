// Package erasure 는 리드-솔로몬 소거 코드다(spec/objstore-design.md 10.9절, 교재 9장 "소거 코드").
//
// GF(2⁸) 위에서 k 개 데이터 조각으로 m 개 패리티 조각을 만들고, k+m 개 중 아무 k 개로 원래 데이터를
// 복원한다. 부호 행렬은 [I_k; C] 꼴이고 C 는 코시 행렬이다 — 코시 행렬은 모든 정사각 부분행렬이 가역이라
// [I_k; C] 에서 어떤 k 행을 골라도 가역이다.
package erasure

// GF(2⁸) 연산. 덧셈은 XOR, 곱셈은 로그·지수 표로 한다. 원시 다항식 x⁸+x⁴+x³+x²+1 (0x11d).
var (
	gfExp [512]byte // 지수 표를 두 배로 늘려 log a + log b 를 나머지 없이 찾는다
	gfLog [256]byte
)

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		gfExp[i] = byte(x)
		gfLog[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11d
		}
	}
	for i := 255; i < 512; i++ {
		gfExp[i] = gfExp[i-255]
	}
}

func gfMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return gfExp[int(gfLog[a])+int(gfLog[b])]
}

func gfInv(a byte) byte {
	if a == 0 {
		panic("GF(2⁸) 에서 0 의 역원은 없다")
	}
	return gfExp[255-int(gfLog[a])]
}

// mulTable 은 상수 c 를 곱하는 256칸 표다. 조각 전체에 같은 계수를 곱할 때 표 한 번 찾기로 끝낸다.
func mulTable(c byte) *[256]byte {
	var t [256]byte
	for i := 0; i < 256; i++ {
		t[i] = gfMul(c, byte(i))
	}
	return &t
}

// invert 는 GF(2⁸) 정사각 행렬의 역행렬을 가우스-조르당 소거로 구한다.
func invert(m [][]byte) ([][]byte, bool) {
	n := len(m)
	a := make([][]byte, n)
	for i := range m {
		a[i] = make([]byte, 2*n)
		copy(a[i], m[i])
		a[i][n+i] = 1
	}
	for col := 0; col < n; col++ {
		pivot := -1
		for r := col; r < n; r++ {
			if a[r][col] != 0 {
				pivot = r
				break
			}
		}
		if pivot < 0 {
			return nil, false
		}
		a[col], a[pivot] = a[pivot], a[col]
		inv := gfInv(a[col][col])
		for j := range a[col] {
			a[col][j] = gfMul(a[col][j], inv)
		}
		for r := 0; r < n; r++ {
			if r == col || a[r][col] == 0 {
				continue
			}
			f := a[r][col]
			for j := range a[r] {
				a[r][j] ^= gfMul(f, a[col][j])
			}
		}
	}
	out := make([][]byte, n)
	for i := range a {
		out[i] = a[i][n:]
	}
	return out, true
}
