package main

import (
	"math/rand/v2"
	"testing"

	"github.com/pableeee/steg/steg/analysis"
)

// The decoy-password attacker's difference features stay near zero for a
// decoy-only image and move clearly once a full hidden layer fills the other
// group: on a smooth plane, the hidden layer's ±1 changes shrink the zero bins
// of the other group's residuals relative to the clean reference.
func TestDecoyFeaturesSeeHiddenLayer(t *testing.T) {
	const w, h = 128, 128
	rng := rand.New(rand.NewPCG(1, 2))
	cover := make([]uint8, w*h)
	for y := range h {
		for x := range w {
			cover[y*w+x] = uint8(80 + x/3 + y/5 + rng.IntN(2))
		}
	}
	single := make([]uint8, w*h)
	if _, err := embedDecoy(single, cover, w, h, 20, rng); err != nil {
		t.Fatal(err)
	}
	plan, err := planLayers(w, h, hiddenMax)
	if err != nil {
		t.Fatal(err)
	}
	layered := make([]uint8, w*h)
	if _, err := embedLayers(layered, cover, w, h, 20, plan, rng); err != nil {
		t.Fatal(err)
	}
	zeroDiff := func(pix []uint8, kind string) float64 {
		f, err := extractFeatures(kind, pix, w, h)
		if err != nil {
			t.Fatal(err)
		}
		if len(f) != featureDim(kind) {
			t.Fatalf("%s: %d features, want %d", kind, len(f), featureDim(kind))
		}
		// The first half is f(other) − f(reference).
		return analysis.ResidualZeroShare(f[:analysis.ResidualDim])
	}
	for _, kind := range []string{featDecoy, featGroup} {
		s, l := zeroDiff(single, kind), zeroDiff(layered, kind)
		t.Logf("%s: zero-bin difference %.4f decoy only, %.4f with hidden layer", kind, s, l)
		if !(l < s-0.05) {
			t.Errorf("%s: hidden layer did not lower the zero bins (%.4f vs %.4f)", kind, l, s)
		}
	}
}
