package analysis

import "fmt"

// Masked residual features: statistics of noise residuals counted only at a
// chosen set of centre pixels, for comparing pixel groups of one image.
//
// A residual is a high-pass filter of the plane, computed on the whole plane
// (its neighbours may belong to any group). A ±1 change at a pixel moves the
// residuals centred on it by 1 or 2, and also the residuals of its neighbours.
// When the centres are split into groups by a partition that is independent of
// the image's geometry, as the grouped layout's public partition is, every
// group sees the same neighbourhood effect on average; what differs between
// groups is the centre pixel's own change. Comparing the masked statistics of
// two groups therefore isolates the changes made in one group, with the other
// group of the same image as the reference. That is the attack the grouped
// layout has to withstand (docs/adr-002-deniable-layers.md).
//
// Residuals at a centre p = (x, y), x and y away from the border:
//
//	h1 = X(x+1, y) − X(x, y)                           first order →
//	v1 = X(x, y+1) − X(x, y)                           first order ↓
//	h2 = X(x−1, y) − 2X(x, y) + X(x+1, y)              second order, horizontal
//	v2 = X(x, y−1) − 2X(x, y) + X(x, y+1)              second order, vertical
//	d2 = X(x−1, y−1) − 2X(x, y) + X(x+1, y+1)          second order, diagonal
//	a2 = X(x+1, y−1) − 2X(x, y) + X(x−1, y+1)          second order, anti-diagonal
//
// each truncated to [−T, T] with T = 4. The feature vector is the normalised
// histogram of each residual (6 × 9 values) followed by the normalised joint
// histogram of (h2, v2) (9 × 9 values, h2 major), ResidualDim values in all.
// Only centres with 1 ≤ x ≤ width−2 and 1 ≤ y ≤ height−2 are counted.

const (
	residualT    = 4
	residualBins = 2*residualT + 1
	residualHist = 6
)

// ResidualDim is the length of the vector MaskedResiduals returns.
const ResidualDim = residualHist*residualBins + residualBins*residualBins

func residualBin(r int) int {
	return min(max(r, -residualT), residualT) + residualT
}

// MaskedResiduals returns the residual features (see the comment at the top of
// residuals.go) of a width×height row-major plane, counted at the centre pixels
// i with mask[i] true, and the number of centres counted. With no centre
// counted the features are all zero.
func MaskedResiduals(plane []uint8, width, height int, mask []bool) ([]float64, int, error) {
	if width < 3 || height < 3 {
		return nil, 0, fmt.Errorf("residuals: plane %d×%d too small, need at least 3×3", width, height)
	}
	if len(plane) != width*height || len(mask) != width*height {
		return nil, 0, fmt.Errorf("residuals: plane has %d values and mask %d, want %d",
			len(plane), len(mask), width*height)
	}
	var counts [ResidualDim]uint32
	joint := residualHist * residualBins
	n := 0
	for y := 1; y < height-1; y++ {
		row := y * width
		for x := 1; x < width-1; x++ {
			p := row + x
			if !mask[p] {
				continue
			}
			c := 2 * int(plane[p])
			l, r := int(plane[p-1]), int(plane[p+1])
			u, d := int(plane[p-width]), int(plane[p+width])
			h2 := residualBin(l + r - c)
			v2 := residualBin(u + d - c)
			counts[0*residualBins+residualBin(r-int(plane[p]))]++
			counts[1*residualBins+residualBin(d-int(plane[p]))]++
			counts[2*residualBins+h2]++
			counts[3*residualBins+v2]++
			counts[4*residualBins+residualBin(int(plane[p-width-1])+int(plane[p+width+1])-c)]++
			counts[5*residualBins+residualBin(int(plane[p-width+1])+int(plane[p+width-1])-c)]++
			counts[joint+h2*residualBins+v2]++
			n++
		}
	}
	out := make([]float64, ResidualDim)
	if n == 0 {
		return out, 0, nil
	}
	for i, c := range counts {
		out[i] = float64(c) / float64(n)
	}
	return out, n, nil
}

// ResidualZeroShare returns the mass of the h2 = 0 and v2 = 0 bins of a
// MaskedResiduals vector, a scalar measure of how quiet the counted centres
// are: ±1 changes at the centres lower it.
func ResidualZeroShare(f []float64) float64 {
	return f[2*residualBins+residualT] + f[3*residualBins+residualT]
}
