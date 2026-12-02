package main

import (
	"fmt"
	"image"

	"github.com/pableeee/steg/steg"
	"github.com/pableeee/steg/steg/analysis"
)

// Feature sets (-features), i.e. what the attacker computes from an image. In
// -layers mode each is a different adversary of docs/adr-002-deniable-layers.md;
// every row of one hidden size is trained and tested on the same images.
const (
	// featSPAM: whole-plane SPAM (686-D). Ignores the layout.
	featSPAM = "spam"
	// featGroup: no password, but knows the format. Computes the public
	// partition from the plaintext salt and compares the two groups' masked
	// residuals (analysis.MaskedResiduals). It does not know which group holds
	// the decoy, so it orders the groups by noisiness: A is the group with the
	// smaller share of zero second-order residuals (h2 = 0 and v2 = 0 bins),
	// B the other. Features: f(A) − f(B), then f(B), 2 × ResidualDim values.
	featGroup = "group"
	// featDecoy: holds the decoy password (the coercion case). It knows the
	// decoy's group and exactly which pixels the decoy wrote, so it compares
	// the other group (O) with the decoy's group minus the decoy's pixels (R),
	// which is untouched cover in both classes. Features: f(O) − f(R), then
	// f(R), 2 × ResidualDim values.
	featDecoy = "decoy"
)

var knownFeatures = []string{featSPAM, featGroup, featDecoy}

// featureDim is the length of the vectors extractFeatures returns for kind.
func featureDim(kind string) int {
	if kind == featSPAM {
		return analysis.SPAMDim
	}
	return 2 * analysis.ResidualDim
}

// extractFeatures computes the feature set kind of an image written by the
// grouped encoder at channels × 1 bit. The residuals come from pix, the R
// plane; featGroup and featDecoy read the salt and, for featDecoy, the decoy
// layer from img, the whole image, as an attacker would. img may be nil for
// featSPAM.
func extractFeatures(kind string, pix []uint8, img *image.RGBA, w, h, channels int) ([]float64, error) {
	switch kind {
	case featSPAM:
		return analysis.SPAM(pix, w, h)
	case featGroup:
		g0, g1, err := steg.PublicGroups(img, 1, channels)
		if err != nil {
			return nil, err
		}
		f0, _, err := analysis.MaskedResiduals(pix, w, h, maskOf(w*h, g0))
		if err != nil {
			return nil, err
		}
		f1, _, err := analysis.MaskedResiduals(pix, w, h, maskOf(w*h, g1))
		if err != nil {
			return nil, err
		}
		if analysis.ResidualZeroShare(f1) < analysis.ResidualZeroShare(f0) {
			f0, f1 = f1, f0
		}
		return diffAndRef(f0, f1), nil
	case featDecoy:
		g0, g1, err := steg.PublicGroups(img, 1, channels)
		if err != nil {
			return nil, err
		}
		gd, written, err := steg.LayerFootprint(img, toolPassword, 1, channels)
		if err != nil {
			return nil, fmt.Errorf("decoy password: %w", err)
		}
		other, ref := g1, g0
		if gd == 1 {
			other, ref = g0, g1
		}
		refMask := maskOf(w*h, ref)
		for _, p := range written {
			refMask[p] = false
		}
		fo, _, err := analysis.MaskedResiduals(pix, w, h, maskOf(w*h, other))
		if err != nil {
			return nil, err
		}
		fr, _, err := analysis.MaskedResiduals(pix, w, h, refMask)
		if err != nil {
			return nil, err
		}
		return diffAndRef(fo, fr), nil
	}
	return nil, fmt.Errorf("unknown feature set %q", kind)
}

func maskOf(n int, pixels []uint32) []bool {
	m := make([]bool, n)
	for _, p := range pixels {
		m[p] = true
	}
	return m
}

// diffAndRef returns f(x) − f(ref) followed by f(ref).
func diffAndRef(fx, fref []float64) []float64 {
	out := make([]float64, 0, 2*len(fx))
	for i := range fx {
		out = append(out, fx[i]-fref[i])
	}
	return append(out, fref...)
}
