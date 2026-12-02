package main

import (
	"math/rand/v2"
	"testing"

	"github.com/pableeee/steg/steg"
	"github.com/pableeee/steg/steg/analysis"
)

// The decoy attacker's difference features stay near zero when the group next to
// the decoy is clean and move clearly once a hidden layer fills part of it:
// on a smooth plane, the hidden layer's ±1 changes shrink the zero bins of the
// other group's residuals relative to the clean reference. The encoder now
// always writes the second group (chaff), so the clean case is built by
// restoring that group to the cover: what the encoder wrote before chaff.
func TestDecoyFeaturesSeeHiddenLayer(t *testing.T) {
	const w, h, size = 128, 128, 500
	rng := rand.New(rand.NewPCG(1, 2))
	cover := make([]uint8, w*h)
	for y := range h {
		for x := range w {
			cover[y*w+x] = uint8(80 + x/3 + y/5 + rng.IntN(2))
		}
	}
	// One encode is too noisy to assert on (the salt, the group choice and the
	// ±1 directions come from crypto/rand, and the gap ranges from 0.02 to
	// 0.10 around a mean of 0.06), so the test averages over several.
	const trials = 8
	var sumSingle, sumLayered float64
	for range trials {
		single := make([]uint8, w*h)
		if _, _, err := embedDecoy(single, cover, w, h, size, layerOpts{channels: 1}, rng); err != nil {
			t.Fatal(err)
		}
		m := planeImage(single, w, h)
		g0, g1, err := steg.PublicGroups(m, 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		decoyGroup, _, err := steg.LayerFootprint(m, toolPassword, 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		other := g1
		if decoyGroup == 1 {
			other = g0
		}
		for _, p := range other {
			single[p] = cover[p]
		}

		plan, err := planLayers(w, h, size, decoyMatch, 1)
		if err != nil {
			t.Fatal(err)
		}
		layered := make([]uint8, w*h)
		if _, _, err := embedLayers(layered, cover, w, h, plan, layerOpts{channels: 1}, rng); err != nil {
			t.Fatal(err)
		}
		zeroDiff := func(pix []uint8, kind string) float64 {
			f, err := extractFeatures(kind, pix, planeImage(pix, w, h), w, h, 1)
			if err != nil {
				t.Fatal(err)
			}
			if len(f) != featureDim(kind) {
				t.Fatalf("%s: %d features, want %d", kind, len(f), featureDim(kind))
			}
			// The first half is f(other) − f(reference).
			return analysis.ResidualZeroShare(f[:analysis.ResidualDim])
		}
		// Only the decoy attacker: the group attacker, without a password, uses the
		// noisier group as the suspect, and with a decoy as large as the hidden
		// layer (which the encoder now requires) both groups are equally noisy.
		sumSingle += zeroDiff(single, featDecoy)
		sumLayered += zeroDiff(layered, featDecoy)
	}
	sm, lm := sumSingle/trials, sumLayered/trials
	t.Logf("decoy: mean zero-bin difference %.4f clean other group, %.4f with hidden layer", sm, lm)
	if !(lm < sm-0.03) {
		t.Errorf("decoy: hidden layer did not lower the zero bins (%.4f vs %.4f)", lm, sm)
	}
}
