package stegjpeg

import (
	"math"

	"github.com/pableeee/steg/jpegdct"
)

// The wet test: an MCU (16x16 luma pixels, 2x2 luma blocks) is "wet" when
// its pixels, rebuilt from its own coefficients only, come within wetMargin
// of 0 or 255 in R, G or B. The iPhone re-encodes blocks with clipped pixels
// differently, so both sides skip wet MCUs; since the test reads nothing but
// the MCU's own coefficients, sender and receiver agree on it as long as the
// channel leaves that MCU alone.
//
// It is computed in integer fixed point so that every platform gets the same
// answer (floating point may be fused differently across architectures).
// Rebuild: dequantize, separable 8x8 IDCT, +128, nearest-neighbour chroma,
// JFIF YCbCr -> RGB without clamping.

const wetMargin = 2

const (
	idctShift = 13            // fractional bits of the IDCT basis
	pixShift  = 2 * idctShift // fractional bits of a rebuilt sample
	colShift  = 16            // fractional bits of the colour constants
)

// idctBasis[u][x] = round(2^13 * sqrt((u == 0 ? 1 : 2)/8) * cos((2x+1)u pi/16)).
var idctBasis [8][8]int64

func init() {
	for u := 0; u < 8; u++ {
		s := math.Sqrt(2.0 / 8)
		if u == 0 {
			s = math.Sqrt(1.0 / 8)
		}
		for x := 0; x < 8; x++ {
			idctBasis[u][x] = int64(math.Round(float64(int64(1)<<idctShift) * s * math.Cos(float64((2*x+1)*u)*math.Pi/16)))
		}
	}
}

// idctBlock rebuilds the 64 samples of b dequantized by q, without the +128
// level shift, scaled by 2^pixShift; out[8*x+y] is row x, column y.
func idctBlock(b *jpegdct.Block, q *jpegdct.QuantTable, out *[64]int64) {
	var t [8][8]int64 // t[u][y] = sum_v d[u][v] C[v][y]
	for u := 0; u < 8; u++ {
		for v := 0; v < 8; v++ {
			d := int64(b[8*u+v]) * int64(q[8*u+v])
			if d == 0 {
				continue
			}
			for y := 0; y < 8; y++ {
				t[u][y] += d * idctBasis[v][y]
			}
		}
	}
	for x := 0; x < 8; x++ {
		for y := 0; y < 8; y++ {
			var s int64
			for u := 0; u < 8; u++ {
				s += idctBasis[u][x] * t[u][y]
			}
			out[8*x+y] = s
		}
	}
}

// wetGrid computes wet MCUs for a carrier whose luma blocks may be edited.
// Chroma is rebuilt once (the scheme never touches it).
type wetGrid struct {
	m      *jpegdct.Image
	mw, mh int
	chroma [][]([64]int64) // per chroma component, per block
}

func newWetGrid(m *jpegdct.Image) *wetGrid {
	y := &m.Components[0]
	g := &wetGrid{m: m, mw: (y.BlocksW + 1) / 2, mh: (y.BlocksH + 1) / 2}
	for ci := 1; ci < len(m.Components); ci++ {
		c := &m.Components[ci]
		px := make([][64]int64, len(c.Blocks))
		for i := range c.Blocks {
			idctBlock(&c.Blocks[i], &c.Quant, &px[i])
		}
		g.chroma = append(g.chroma, px)
	}
	return g
}

// mcuOf returns the MCU index of luma block index bi.
func (g *wetGrid) mcuOf(bi int) int {
	bw := g.m.Components[0].BlocksW
	return (bi/bw/2)*g.mw + (bi%bw)/2
}

// compute returns the wet mask of the MCUs, reading luma from blocks
// (same layout as Components[0].Blocks).
func (g *wetGrid) compute(blocks []jpegdct.Block) []bool {
	wet := make([]bool, g.mw*g.mh)
	for i := range wet {
		wet[i] = g.mcuWet(blocks, i)
	}
	return wet
}

// mcuWet tests MCU i.
func (g *wetGrid) mcuWet(blocks []jpegdct.Block, i int) bool {
	m := g.m
	y := &m.Components[0]
	const one = int64(1) << pixShift
	lo := int64(wetMargin) << (pixShift + colShift)
	hi := int64(255-wetMargin) << (pixShift + colShift)
	my, mx := i/g.mw, i%g.mw
	var luma [64]int64
	for j := 0; j < 4; j++ {
		by, bx := 2*my+j/2, 2*mx+j%2
		if by >= y.BlocksH || bx >= y.BlocksW {
			continue
		}
		idctBlock(&blocks[by*y.BlocksW+bx], &y.Quant, &luma)
		for p := 0; p < 64; p++ {
			Y := (luma[p] + 128*one) << colShift
			if len(g.chroma) < 2 {
				if Y < lo || Y > hi {
					return true
				}
				continue
			}
			// Luma sample position in luma-component coordinates.
			ly, lx := 8*by+p/8, 8*bx+p%8
			var cbcr [2]int64
			for k := 0; k < 2; k++ {
				c := &m.Components[k+1]
				cy, cx := ly*c.V/y.V, lx*c.H/y.H
				cby, cbx, py, px := cy/8, cx/8, cy%8, cx%8
				if cby >= c.BlocksH {
					cby, py = c.BlocksH-1, 7
				}
				if cbx >= c.BlocksW {
					cbx, px = c.BlocksW-1, 7
				}
				cbcr[k] = g.chroma[k][cby*c.BlocksW+cbx][8*py+px]
			}
			cb, cr := cbcr[0], cbcr[1]
			r := Y + 91881*cr
			gg := Y - 22554*cb - 46802*cr
			b := Y + 116130*cb
			if r < lo || r > hi || gg < lo || gg > hi || b < lo || b > hi {
				return true
			}
		}
	}
	return false
}
