package stegjpeg

import "errors"

// Reed-Solomon over GF(256) (primitive polynomial x^8+x^4+x^3+x^2+1, 0x11d,
// generator alpha = 2, first consecutive root alpha^0), systematic, with
// errors-and-erasures decoding: Berlekamp-Massey initialised with the erasure
// locator, Chien search and Forney's formula. A codeword is a byte slice whose
// first byte is the coefficient of the highest power: position j holds the
// coefficient of x^(n-1-j). Codewords shorter than 255 are shortened codes.

var (
	gfExp [512]byte
	gfLog [256]int
)

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		gfExp[i] = byte(x)
		gfLog[x] = i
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
	return gfExp[gfLog[a]+gfLog[b]]
}

func gfDiv(a, b byte) byte {
	if b == 0 {
		panic("stegjpeg: GF(256) division by zero")
	}
	if a == 0 {
		return 0
	}
	return gfExp[gfLog[a]+255-gfLog[b]]
}

// gfPow returns alpha^e for any integer e.
func gfPow(e int) byte {
	e %= 255
	if e < 0 {
		e += 255
	}
	return gfExp[e]
}

// Polynomials below are low-degree first: p[i] is the coefficient of x^i.

// polyEval evaluates a low-degree-first polynomial at x (Horner).
func polyEval(p []byte, x byte) byte {
	var y byte
	for i := len(p) - 1; i >= 0; i-- {
		y = gfMul(y, x) ^ p[i]
	}
	return y
}

func polyMul(a, b []byte) []byte {
	out := make([]byte, len(a)+len(b)-1)
	for i, ai := range a {
		if ai == 0 {
			continue
		}
		for j, bj := range b {
			out[i+j] ^= gfMul(ai, bj)
		}
	}
	return out
}

// errRSDecode reports a codeword that could not be corrected.
var errRSDecode = errors.New("stegjpeg: Reed-Solomon decoding failed")

// rsCode is a Reed-Solomon code with nsym parity bytes.
type rsCode struct {
	nsym int
	gen  []byte // generator polynomial, high-degree first, gen[0] = 1.
}

func newRS(nsym int) *rsCode {
	g := []byte{1} // low-degree first while building
	for i := 0; i < nsym; i++ {
		g = polyMul(g, []byte{gfPow(i), 1}) // (x + alpha^i)
	}
	gen := make([]byte, len(g))
	for i := range g {
		gen[i] = g[len(g)-1-i]
	}
	return &rsCode{nsym: nsym, gen: gen}
}

// encode returns msg followed by its nsym parity bytes. len(msg)+nsym <= 255.
func (c *rsCode) encode(msg []byte) []byte {
	if len(msg)+c.nsym > 255 {
		panic("stegjpeg: Reed-Solomon codeword longer than 255")
	}
	out := make([]byte, len(msg)+c.nsym)
	copy(out, msg)
	// Long division of msg*x^nsym by gen; the remainder lands in the tail.
	for i := 0; i < len(msg); i++ {
		coef := out[i]
		if coef == 0 {
			continue
		}
		for j := 1; j < len(c.gen); j++ {
			out[i+j] ^= gfMul(c.gen[j], coef)
		}
	}
	copy(out, msg)
	return out
}

// syndromes returns S_i = r(alpha^i), i = 0..nsym-1, and whether all are 0.
func (c *rsCode) syndromes(r []byte) ([]byte, bool) {
	s := make([]byte, c.nsym)
	zero := true
	for i := range s {
		var y byte
		x := gfPow(i)
		for _, b := range r { // r[0] is the highest power
			y = gfMul(y, x) ^ b
		}
		s[i] = y
		zero = zero && y == 0
	}
	return s, zero
}

// decode corrects codeword r in place given the positions of erased bytes
// (their values are ignored). It returns the number of errors found outside
// the erasures. It fails when 2*errors + erasures exceeds nsym as far as the
// decoder can tell; like any bounded-distance decoder it can, very rarely,
// mis-correct a word that is beyond the bound into another codeword, which
// is why the payload carries a MAC.
func (c *rsCode) decode(r []byte, erasures []int) (int, error) {
	n := len(r)
	if n > 255 || n <= c.nsym {
		return 0, errRSDecode
	}
	f := len(erasures)
	if f > c.nsym {
		return 0, errRSDecode
	}
	for _, j := range erasures {
		if j < 0 || j >= n {
			return 0, errRSDecode
		}
		r[j] = 0
	}
	s, zero := c.syndromes(r)
	if zero {
		return 0, nil
	}

	// Erasure locator Gamma(x) = prod (1 + X_j x), X_j = alpha^(n-1-j).
	lambda := []byte{1}
	for _, j := range erasures {
		lambda = polyMul(lambda, []byte{1, gfPow(n - 1 - j)})
	}
	b := append([]byte(nil), lambda...)
	L := f
	for k := f; k < c.nsym; k++ {
		// Discrepancy.
		var delta byte
		for i := 0; i <= L && i < len(lambda); i++ {
			if k-i >= 0 {
				delta ^= gfMul(lambda[i], s[k-i])
			}
		}
		xb := append([]byte{0}, b...) // x*B(x)
		if delta == 0 {
			b = xb
			continue
		}
		t := make([]byte, max(len(lambda), len(xb)))
		copy(t, lambda)
		for i, v := range xb {
			t[i] ^= gfMul(delta, v)
		}
		if 2*L <= k+f {
			inv := gfDiv(1, delta)
			b = make([]byte, len(lambda))
			for i, v := range lambda {
				b[i] = gfMul(inv, v)
			}
			L = k + 1 + f - L
		} else {
			b = xb
		}
		lambda = t
	}
	// Trim and check the degree.
	deg := len(lambda) - 1
	for deg > 0 && lambda[deg] == 0 {
		deg--
	}
	lambda = lambda[:deg+1]
	if deg != L || 2*(L-f)+f > c.nsym || deg == 0 {
		return 0, errRSDecode
	}

	// Chien search over the positions of this (possibly shortened) code.
	var pos []int
	for j := 0; j < n; j++ {
		if polyEval(lambda, gfPow(-(n - 1 - j))) == 0 {
			pos = append(pos, j)
		}
	}
	if len(pos) != deg {
		return 0, errRSDecode
	}

	// Error evaluator Omega(x) = S(x) Lambda(x) mod x^nsym.
	omega := polyMul(s, lambda)
	if len(omega) > c.nsym {
		omega = omega[:c.nsym]
	}
	// Formal derivative of Lambda.
	dl := make([]byte, max(len(lambda)-1, 1))
	for i := 1; i < len(lambda); i += 2 {
		dl[i-1] = lambda[i]
	}
	for _, j := range pos {
		x := gfPow(n - 1 - j)
		xinv := gfPow(-(n - 1 - j))
		den := polyEval(dl, xinv)
		if den == 0 {
			return 0, errRSDecode
		}
		r[j] ^= gfMul(x, gfDiv(polyEval(omega, xinv), den))
	}
	if _, zero := c.syndromes(r); !zero {
		return 0, errRSDecode
	}
	errs := 0
	isErasure := make(map[int]bool, f)
	for _, j := range erasures {
		isErasure[j] = true
	}
	for _, j := range pos {
		if !isErasure[j] {
			errs++
		}
	}
	return errs, nil
}
