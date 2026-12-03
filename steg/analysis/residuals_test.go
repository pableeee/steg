package analysis

import (
	"math"
	"math/rand"
	"testing"
)

func TestMaskedResidualsHandComputed(t *testing.T) {
	// 3×3 plane: only the centre (1, 1) is an interior pixel.
	plane := []uint8{
		10, 11, 12,
		13, 20, 15,
		16, 17, 30,
	}
	mask := make([]bool, 9)
	mask[4] = true
	f, n, err := MaskedResiduals(plane, 3, 3, mask)
	if err != nil || n != 1 {
		t.Fatalf("n = %d, err = %v", n, err)
	}
	// h1 = 15−20 = −5 → −4; v1 = 17−20 = −3; h2 = 13+15−40 = −12 → −4;
	// v2 = 11+17−40 = −12 → −4; d2 = 10+30−40 = 0; a2 = 12+16−40 = −12 → −4.
	want := map[int]float64{
		0*9 + 0: 1, 1*9 + 1: 1, 2*9 + 0: 1, 3*9 + 0: 1, 4*9 + 4: 1, 5*9 + 0: 1,
		54 + 0*9 + 0: 1,
	}
	for i, v := range f {
		if v != want[i] {
			t.Errorf("feature %d = %v, want %v", i, v, want[i])
		}
	}
}

// Each residual histogram sums to 1, and a mask that selects nothing gives
// zeros.
func TestMaskedResidualsNormalised(t *testing.T) {
	const w, h = 40, 30
	plane := make([]uint8, w*h)
	rand.New(rand.NewSource(1)).Read(plane)
	mask := make([]bool, w*h)
	for i := range mask {
		mask[i] = i%3 == 0
	}
	f, n, err := MaskedResiduals(plane, w, h, mask)
	if err != nil || n == 0 {
		t.Fatalf("n = %d, err = %v", n, err)
	}
	for k := 0; k < residualHist+1; k++ {
		lo, hi := k*residualBins, (k+1)*residualBins
		if k == residualHist {
			hi = ResidualDim
		}
		var s float64
		for _, v := range f[lo:hi] {
			s += v
		}
		if math.Abs(s-1) > 1e-12 {
			t.Errorf("histogram %d sums to %v", k, s)
		}
	}
	f, n, _ = MaskedResiduals(plane, w, h, make([]bool, w*h))
	if n != 0 {
		t.Fatalf("empty mask counted %d centres", n)
	}
	for i, v := range f {
		if v != 0 {
			t.Fatalf("feature %d = %v with an empty mask", i, v)
		}
	}
}

// ±1 changes at the masked centres widen their residual distribution: the
// zero bin of h2 shrinks, while an unmasked reference group is barely moved.
func TestMaskedResidualsSeeCentreChanges(t *testing.T) {
	const w, h = 256, 256
	rng := rand.New(rand.NewSource(2))
	plane := make([]uint8, w*h)
	for y := range h { // smooth gradient with mild noise: h2 mostly near 0
		for x := range w {
			plane[y*w+x] = uint8(64 + x/4 + y/8 + rng.Intn(2))
		}
	}
	a := make([]bool, w*h)
	b := make([]bool, w*h)
	for i := range a {
		if rng.Intn(2) == 0 {
			a[i] = true
		} else {
			b[i] = true
		}
	}
	fa0, _, _ := MaskedResiduals(plane, w, h, a)
	fb0, _, _ := MaskedResiduals(plane, w, h, b)
	for i := range plane {
		if a[i] && rng.Intn(2) == 0 {
			plane[i] = uint8(int(plane[i]) + 2*rng.Intn(2) - 1)
		}
	}
	fa1, _, _ := MaskedResiduals(plane, w, h, a)
	fb1, _, _ := MaskedResiduals(plane, w, h, b)
	zero := 2*residualBins + residualT // h2 = 0
	dA := fa0[zero] - fa1[zero]
	dB := fb0[zero] - fb1[zero]
	if !(dA > 2*dB && dA > 0.02) {
		t.Fatalf("h2 zero bin fell by %.4f in the changed group and %.4f in the reference", dA, dB)
	}
}
