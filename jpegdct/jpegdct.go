// Package jpegdct reads and writes the quantized DCT coefficients of JPEG
// files, which the standard library's image/jpeg does not expose.
//
// [Decode] parses baseline, extended-sequential (8-bit) and progressive
// Huffman-coded JPEGs, with any sampling factors and restart intervals, into
// an [Image]: per component, its blocks in raster order, each holding 64
// quantized coefficients in natural order, plus the component's quantization
// table. Nothing is dequantized or transformed. Arithmetic coding, 12-bit
// samples, lossless and hierarchical JPEGs and DNL markers are rejected with
// an [UnsupportedError]. Metadata segments (APPn, COM) are skipped.
//
// [Encode] writes an Image back as a single-frame sequential Huffman JPEG with
// exactly the given coefficients and tables (no requantization), so
// Decode(Encode(m)) returns m's coefficients. [FromImage] makes a carrier from
// pixels.
//
// # Coefficient order
//
// Blocks and quantization tables use natural (row-major) order, not zig-zag:
// index 8*u + v holds vertical frequency u (row) and horizontal frequency v
// (column); index 0 is DC. This matches python jpeglib's arrays, where
// Y[by, bx, u, v] is Components[0].Blocks[by*BlocksW+bx][8*u+v], and libjpeg's
// JCOEF blocks.
//
// The reader and the entropy coder are forked from Go's image/jpeg (BSD
// license, see LICENSE.golang).
package jpegdct

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"io"
)

// Block holds the 64 quantized DCT coefficients of an 8x8 block in natural
// order: index 8*u + v is vertical frequency u, horizontal frequency v.
type Block [64]int32

// QuantTable is a quantization table in natural order, like [Block].
type QuantTable [64]uint16

// Component is one color component (Y, Cb, Cr or gray) of an [Image].
type Component struct {
	// ID is the component identifier from the frame header (1, 2, 3 for
	// JFIF YCbCr).
	ID uint8
	// H and V are the sampling factors (1-4). A single-component image
	// always has H = V = 1.
	H, V int
	// BlocksW and BlocksH are the number of blocks per row and per column
	// that cover the component's samples: ceil(ceil(Width*H/Hmax)/8) and
	// likewise for the height. Blocks that exist only to pad an MCU are not
	// included.
	BlocksW, BlocksH int
	// Quant is the component's quantization table.
	Quant QuantTable
	// Blocks has BlocksW*BlocksH blocks in raster order.
	Blocks []Block
}

// Block returns the block at block column bx, block row by.
func (c *Component) Block(bx, by int) *Block {
	return &c.Blocks[by*c.BlocksW+bx]
}

// Image is a JPEG image as quantized DCT coefficients.
type Image struct {
	Width, Height int
	Components    []Component

	// Progressive and RestartInterval describe the file Decode read. Encode
	// ignores them: it always writes a sequential file without restarts.
	Progressive     bool
	RestartInterval int
}

// Clone returns a deep copy of m.
func (m *Image) Clone() *Image {
	c := *m
	c.Components = make([]Component, len(m.Components))
	for i, comp := range m.Components {
		comp.Blocks = append([]Block(nil), comp.Blocks...)
		c.Components[i] = comp
	}
	return &c
}

// maxSampling returns the largest horizontal and vertical sampling factors.
func (m *Image) maxSampling() (hmax, vmax int) {
	hmax, vmax = 1, 1
	for _, c := range m.Components {
		hmax, vmax = max(hmax, c.H), max(vmax, c.V)
	}
	return hmax, vmax
}

// Validate checks that m is consistent and that Encode can write it: 1 or 3
// components, dimensions in 1..65535, sampling factors in 1..4, block counts
// that match the dimensions and sampling factors, nonzero quantization steps,
// and coefficients within the 8-bit JPEG ranges (|AC| <= 1023, |DC| <= 2047).
func (m *Image) Validate() error {
	if m.Width < 1 || m.Width > 0xffff || m.Height < 1 || m.Height > 0xffff {
		return fmt.Errorf("jpegdct: bad dimensions %dx%d", m.Width, m.Height)
	}
	n := len(m.Components)
	if n != 1 && n != 3 {
		return fmt.Errorf("jpegdct: %d components, want 1 or 3", n)
	}
	hmax, vmax := m.maxSampling()
	for i := range m.Components {
		c := &m.Components[i]
		if c.H < 1 || c.H > 4 || c.V < 1 || c.V > 4 {
			return fmt.Errorf("jpegdct: component %d: bad sampling factors %dx%d", i, c.H, c.V)
		}
		if n == 1 && (c.H != 1 || c.V != 1) {
			return fmt.Errorf("jpegdct: single component must have sampling factors 1x1")
		}
		for j := 0; j < i; j++ {
			if m.Components[j].ID == c.ID {
				return fmt.Errorf("jpegdct: repeated component ID %d", c.ID)
			}
		}
		bw := (m.Width*c.H + 8*hmax - 1) / (8 * hmax)
		bh := (m.Height*c.V + 8*vmax - 1) / (8 * vmax)
		if c.BlocksW != bw || c.BlocksH != bh || len(c.Blocks) != bw*bh {
			return fmt.Errorf("jpegdct: component %d: %dx%d blocks (%d stored), want %dx%d",
				i, c.BlocksW, c.BlocksH, len(c.Blocks), bw, bh)
		}
		for _, q := range c.Quant {
			if q == 0 {
				return fmt.Errorf("jpegdct: component %d: zero quantization step", i)
			}
		}
		for bi := range c.Blocks {
			b := &c.Blocks[bi]
			if b[0] < -2047 || b[0] > 2047 {
				return fmt.Errorf("jpegdct: component %d block %d: DC %d out of range", i, bi, b[0])
			}
			for k := 1; k < 64; k++ {
				if b[k] < -1023 || b[k] > 1023 {
					return fmt.Errorf("jpegdct: component %d block %d: AC %d out of range", i, bi, b[k])
				}
			}
		}
	}
	return nil
}

// Decode reads a JPEG from r and returns its quantized coefficients.
func Decode(r io.Reader) (*Image, error) {
	var d decoder
	if err := d.decode(r); err != nil {
		return nil, err
	}
	m := &Image{
		Width:           d.width,
		Height:          d.height,
		Components:      make([]Component, d.nComp),
		Progressive:     d.progressive,
		RestartInterval: d.ri,
	}
	for i := range m.Components {
		dc := &d.comp[i]
		c := &m.Components[i]
		c.ID, c.H, c.V = dc.c, dc.h, dc.v
		c.BlocksW, c.BlocksH = dc.bw, dc.bh
		for zig := 0; zig < blockSize; zig++ {
			c.Quant[unzig[zig]] = uint16(d.compQuant[i][zig])
		}
		c.Blocks = make([]Block, dc.bw*dc.bh)
		grid := d.coeffs[i]
		for by := 0; by < dc.bh; by++ {
			for bx := 0; bx < dc.bw; bx++ {
				c.Blocks[by*dc.bw+bx] = Block(grid[by*dc.pw+bx])
			}
		}
	}
	return m, nil
}

// FromImage makes a carrier from pixels: it encodes img with image/jpeg at
// the given IJG quality (1-100; 4:2:0 for color images, one component for
// *image.Gray, standard IJG tables scaled by quality) and returns the
// coefficients of the result.
func FromImage(img image.Image, quality int) (*Image, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return Decode(&buf)
}

// Pixels encodes m and decodes the result with image/jpeg, which is what a
// viewer (or a recompressing channel) sees.
func Pixels(m *Image) (image.Image, error) {
	var buf bytes.Buffer
	if err := Encode(&buf, m, nil); err != nil {
		return nil, err
	}
	return jpeg.Decode(&buf)
}
