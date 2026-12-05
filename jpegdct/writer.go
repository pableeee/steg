// Copyright 2011 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.
//
// The LICENSE file referred to above is LICENSE.golang in this directory.
// Forked from Go 1.25 src/image/jpeg/writer.go. Changes: blocks come from an
// Image as quantized coefficients (no color conversion, FDCT or
// quantization); quantization tables, component IDs and sampling factors are
// written as given; Huffman tables are the standard ones of section K.3 or,
// optionally, optimized ones (section K.2); a JFIF APP0 segment is written.

package jpegdct

import (
	"bufio"
	"fmt"
	"io"
)

// bitCount counts the number of bits needed to hold an integer.
func bitCount(a uint32) uint32 {
	n := uint32(0)
	for a != 0 {
		n++
		a >>= 1
	}
	return n
}

// huffmanSpec specifies a Huffman encoding.
type huffmanSpec struct {
	// count[i] is the number of codes of length i+1 bits.
	count [16]byte
	// value[i] is the decoded value of the i'th codeword.
	value []byte
}

// stdHuffmanSpec holds the tables of section K.3: luminance DC, luminance AC,
// chrominance DC, chrominance AC.
var stdHuffmanSpec = [4]huffmanSpec{
	// Luminance DC.
	{
		[16]byte{0, 1, 5, 1, 1, 1, 1, 1, 1, 0, 0, 0, 0, 0, 0, 0},
		[]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11},
	},
	// Luminance AC.
	{
		[16]byte{0, 2, 1, 3, 3, 2, 4, 3, 5, 5, 4, 4, 0, 0, 1, 125},
		[]byte{
			0x01, 0x02, 0x03, 0x00, 0x04, 0x11, 0x05, 0x12,
			0x21, 0x31, 0x41, 0x06, 0x13, 0x51, 0x61, 0x07,
			0x22, 0x71, 0x14, 0x32, 0x81, 0x91, 0xa1, 0x08,
			0x23, 0x42, 0xb1, 0xc1, 0x15, 0x52, 0xd1, 0xf0,
			0x24, 0x33, 0x62, 0x72, 0x82, 0x09, 0x0a, 0x16,
			0x17, 0x18, 0x19, 0x1a, 0x25, 0x26, 0x27, 0x28,
			0x29, 0x2a, 0x34, 0x35, 0x36, 0x37, 0x38, 0x39,
			0x3a, 0x43, 0x44, 0x45, 0x46, 0x47, 0x48, 0x49,
			0x4a, 0x53, 0x54, 0x55, 0x56, 0x57, 0x58, 0x59,
			0x5a, 0x63, 0x64, 0x65, 0x66, 0x67, 0x68, 0x69,
			0x6a, 0x73, 0x74, 0x75, 0x76, 0x77, 0x78, 0x79,
			0x7a, 0x83, 0x84, 0x85, 0x86, 0x87, 0x88, 0x89,
			0x8a, 0x92, 0x93, 0x94, 0x95, 0x96, 0x97, 0x98,
			0x99, 0x9a, 0xa2, 0xa3, 0xa4, 0xa5, 0xa6, 0xa7,
			0xa8, 0xa9, 0xaa, 0xb2, 0xb3, 0xb4, 0xb5, 0xb6,
			0xb7, 0xb8, 0xb9, 0xba, 0xc2, 0xc3, 0xc4, 0xc5,
			0xc6, 0xc7, 0xc8, 0xc9, 0xca, 0xd2, 0xd3, 0xd4,
			0xd5, 0xd6, 0xd7, 0xd8, 0xd9, 0xda, 0xe1, 0xe2,
			0xe3, 0xe4, 0xe5, 0xe6, 0xe7, 0xe8, 0xe9, 0xea,
			0xf1, 0xf2, 0xf3, 0xf4, 0xf5, 0xf6, 0xf7, 0xf8,
			0xf9, 0xfa,
		},
	},
	// Chrominance DC.
	{
		[16]byte{0, 3, 1, 1, 1, 1, 1, 1, 1, 1, 1, 0, 0, 0, 0, 0},
		[]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11},
	},
	// Chrominance AC.
	{
		[16]byte{0, 2, 1, 2, 4, 4, 3, 4, 7, 5, 4, 4, 0, 1, 2, 119},
		[]byte{
			0x00, 0x01, 0x02, 0x03, 0x11, 0x04, 0x05, 0x21,
			0x31, 0x06, 0x12, 0x41, 0x51, 0x07, 0x61, 0x71,
			0x13, 0x22, 0x32, 0x81, 0x08, 0x14, 0x42, 0x91,
			0xa1, 0xb1, 0xc1, 0x09, 0x23, 0x33, 0x52, 0xf0,
			0x15, 0x62, 0x72, 0xd1, 0x0a, 0x16, 0x24, 0x34,
			0xe1, 0x25, 0xf1, 0x17, 0x18, 0x19, 0x1a, 0x26,
			0x27, 0x28, 0x29, 0x2a, 0x35, 0x36, 0x37, 0x38,
			0x39, 0x3a, 0x43, 0x44, 0x45, 0x46, 0x47, 0x48,
			0x49, 0x4a, 0x53, 0x54, 0x55, 0x56, 0x57, 0x58,
			0x59, 0x5a, 0x63, 0x64, 0x65, 0x66, 0x67, 0x68,
			0x69, 0x6a, 0x73, 0x74, 0x75, 0x76, 0x77, 0x78,
			0x79, 0x7a, 0x82, 0x83, 0x84, 0x85, 0x86, 0x87,
			0x88, 0x89, 0x8a, 0x92, 0x93, 0x94, 0x95, 0x96,
			0x97, 0x98, 0x99, 0x9a, 0xa2, 0xa3, 0xa4, 0xa5,
			0xa6, 0xa7, 0xa8, 0xa9, 0xaa, 0xb2, 0xb3, 0xb4,
			0xb5, 0xb6, 0xb7, 0xb8, 0xb9, 0xba, 0xc2, 0xc3,
			0xc4, 0xc5, 0xc6, 0xc7, 0xc8, 0xc9, 0xca, 0xd2,
			0xd3, 0xd4, 0xd5, 0xd6, 0xd7, 0xd8, 0xd9, 0xda,
			0xe2, 0xe3, 0xe4, 0xe5, 0xe6, 0xe7, 0xe8, 0xe9,
			0xea, 0xf2, 0xf3, 0xf4, 0xf5, 0xf6, 0xf7, 0xf8,
			0xf9, 0xfa,
		},
	},
}

// huffmanLUT maps a symbol to its codeword: the 8 most significant bits hold
// the codeword size in bits (0 if the symbol has no code) and the 24 least
// significant bits hold the codeword.
type huffmanLUT [256]uint32

func (h *huffmanLUT) init(s huffmanSpec) {
	*h = huffmanLUT{}
	code, k := uint32(0), 0
	for i := 0; i < len(s.count); i++ {
		nBits := uint32(i+1) << 24
		for j := uint8(0); j < s.count[i]; j++ {
			h[s.value[k]] = nBits | code
			code++
			k++
		}
		code <<= 1
	}
}

// Options are the encoding parameters. A nil *Options means the defaults.
type Options struct {
	// OptimizeHuffman builds Huffman tables from the image's own symbol
	// statistics (section K.2, as libjpeg's optimize_coding) instead of the
	// standard tables of section K.3. Files are smaller; the coefficients
	// are the same either way.
	OptimizeHuffman bool
}

// errSymbolNotCoded reports a symbol that the Huffman table cannot code.
var errSymbolNotCoded = fmt.Errorf("jpegdct: coefficient has no code in the Huffman table")

// encoder encodes an Image to the JPEG format.
type encoder struct {
	w   *bufio.Writer
	err error
	// bits and nBits are accumulated bits to write to w.
	bits, nBits uint32

	// counting makes emitHuff count symbols in freq instead of writing.
	counting bool
	freq     [4][257]int64 // per Huffman slot (DC0, AC0, DC1, AC1); [256] reserved.
	lut      [4]huffmanLUT
	specs    [4]huffmanSpec
}

func (e *encoder) write(p []byte) {
	if e.err != nil {
		return
	}
	_, e.err = e.w.Write(p)
}

func (e *encoder) writeByte(b byte) {
	if e.err != nil {
		return
	}
	e.err = e.w.WriteByte(b)
}

// emit emits the least significant nBits bits of bits to the bit-stream.
// The precondition is bits < 1<<nBits && nBits <= 16.
func (e *encoder) emit(bits, nBits uint32) {
	if e.counting {
		return
	}
	nBits += e.nBits
	bits <<= 32 - nBits
	bits |= e.bits
	for nBits >= 8 {
		b := uint8(bits >> 24)
		e.writeByte(b)
		if b == 0xff {
			e.writeByte(0x00)
		}
		bits <<= 8
		nBits -= 8
	}
	e.bits, e.nBits = bits, nBits
}

// emitHuff emits the given symbol with the Huffman table in slot h.
func (e *encoder) emitHuff(h int, value int32) {
	if e.counting {
		e.freq[h][value]++
		return
	}
	x := e.lut[h][value]
	if x == 0 {
		if e.err == nil {
			e.err = errSymbolNotCoded
		}
		return
	}
	e.emit(x&(1<<24-1), x>>24)
}

// emitHuffRLE emits a run of runLength zeros followed by value (section
// F.1.2.2.1), or a DC difference when runLength is 0 in a DC table.
func (e *encoder) emitHuffRLE(h int, runLength, value int32) {
	a, b := value, value
	if a < 0 {
		a, b = -value, value-1
	}
	nBits := bitCount(uint32(a))
	e.emitHuff(h, runLength<<4|int32(nBits))
	if nBits > 0 {
		e.emit(uint32(b)&(1<<nBits-1), nBits)
	}
}

// writeMarkerHeader writes the header for a marker with the given length.
func (e *encoder) writeMarkerHeader(marker uint8, markerlen int) {
	e.write([]byte{0xff, marker, uint8(markerlen >> 8), uint8(markerlen & 0xff)})
}

// writeBlock writes the coefficients of b (natural order), returning its DC
// value. dcSlot and acSlot are Huffman slots.
func (e *encoder) writeBlock(b *Block, dcSlot, acSlot int, prevDC int32) int32 {
	diff := b[0] - prevDC
	if diff < -2047 || diff > 2047 {
		if e.err == nil {
			e.err = fmt.Errorf("jpegdct: DC difference %d out of range", diff)
		}
		return b[0]
	}
	e.emitHuffRLE(dcSlot, 0, diff)
	runLength := int32(0)
	for zig := 1; zig < blockSize; zig++ {
		ac := b[unzig[zig]]
		if ac == 0 {
			runLength++
			continue
		}
		for runLength > 15 {
			e.emitHuff(acSlot, 0xf0)
			runLength -= 16
		}
		e.emitHuffRLE(acSlot, runLength, ac)
		runLength = 0
	}
	if runLength > 0 {
		e.emitHuff(acSlot, 0x00)
	}
	return b[0]
}

// writeScans writes the entropy-coded data of m: one interleaved scan when
// the sampling factors allow it (sum of H*V <= 10), else one scan per
// component. scanFn receives the component indexes of each scan before its
// data, to write the SOS header.
func (e *encoder) writeScans(m *Image, scanFn func(comps []int)) {
	hmax, vmax := m.maxSampling()
	mxx := (m.Width + 8*hmax - 1) / (8 * hmax)
	myy := (m.Height + 8*vmax - 1) / (8 * vmax)
	slot := func(ci int) (int, int) {
		if ci == 0 {
			return 0, 1
		}
		return 2, 3
	}

	totalHV := 0
	for _, c := range m.Components {
		totalHV += c.H * c.V
	}
	if len(m.Components) > 1 && totalHV <= 10 {
		comps := make([]int, len(m.Components))
		for i := range comps {
			comps[i] = i
		}
		scanFn(comps)
		var dummy Block
		prevDC := make([]int32, len(m.Components))
		for my := 0; my < myy; my++ {
			for mx := 0; mx < mxx; mx++ {
				for ci := range m.Components {
					c := &m.Components[ci]
					dcs, acs := slot(ci)
					for j := 0; j < c.H*c.V; j++ {
						bx := c.H*mx + j%c.H
						by := c.V*my + j/c.H
						if bx < c.BlocksW && by < c.BlocksH {
							prevDC[ci] = e.writeBlock(c.Block(bx, by), dcs, acs, prevDC[ci])
						} else {
							// MCU padding: decoders discard it. Repeat the
							// previous DC with no AC, which costs the fewest
							// bits.
							dummy[0] = prevDC[ci]
							e.writeBlock(&dummy, dcs, acs, prevDC[ci])
						}
					}
				}
			}
		}
		e.emit(0x7f, 7) // Pad the last byte with 1's.
		e.bits, e.nBits = 0, 0
		return
	}
	for ci := range m.Components {
		scanFn([]int{ci})
		c := &m.Components[ci]
		dcs, acs := slot(ci)
		prevDC := int32(0)
		for i := range c.Blocks {
			prevDC = e.writeBlock(&c.Blocks[i], dcs, acs, prevDC)
		}
		e.emit(0x7f, 7)
		e.bits, e.nBits = 0, 0
	}
}

// Encode writes m to w as a sequential Huffman JPEG (baseline when every
// quantization step fits in 8 bits, else extended sequential with 16-bit
// tables) with m's coefficients, quantization tables, component IDs and
// sampling factors exactly as given. A JFIF APP0 segment is written, so a
// 3-component image is read as YCbCr. m must pass [Image.Validate].
func Encode(w io.Writer, m *Image, o *Options) error {
	if err := m.Validate(); err != nil {
		return err
	}
	var e encoder
	if o != nil && o.OptimizeHuffman {
		e.counting = true
		e.writeScans(m, func([]int) {})
		e.counting = false
		if e.err != nil {
			return e.err
		}
		nSlots := 4
		if len(m.Components) == 1 {
			nSlots = 2
		}
		for i := 0; i < nSlots; i++ {
			e.specs[i] = optimalSpec(&e.freq[i])
		}
	} else {
		e.specs = stdHuffmanSpec
	}
	for i := range e.specs {
		e.lut[i].init(e.specs[i])
	}

	// Distinct quantization tables, at most 4.
	var tables []QuantTable
	tq := make([]int, len(m.Components))
	wide := false
	for ci, c := range m.Components {
		tq[ci] = -1
		for ti, t := range tables {
			if t == c.Quant {
				tq[ci] = ti
			}
		}
		if tq[ci] < 0 {
			tables = append(tables, c.Quant)
			tq[ci] = len(tables) - 1
		}
		for _, q := range c.Quant {
			if q > 255 {
				wide = true
			}
		}
	}

	e.w = bufio.NewWriter(w)
	// SOI and JFIF APP0 (version 1.01, no density units, 1:1, no thumbnail).
	e.write([]byte{0xff, soiMarker})
	e.writeMarkerHeader(app0Marker, 16)
	e.write([]byte{'J', 'F', 'I', 'F', 0, 1, 1, 0, 0, 1, 0, 1, 0, 0})

	// DQT.
	pq, qlen := byte(0), blockSize
	if wide {
		pq, qlen = 1, 2*blockSize
	}
	e.writeMarkerHeader(dqtMarker, 2+len(tables)*(1+qlen))
	for ti, t := range tables {
		e.writeByte(pq<<4 | byte(ti))
		for zig := 0; zig < blockSize; zig++ {
			q := t[unzig[zig]]
			if wide {
				e.writeByte(byte(q >> 8))
			}
			e.writeByte(byte(q))
		}
	}

	// SOF0 or SOF1.
	sof := byte(sof0Marker)
	if wide {
		sof = sof1Marker
	}
	n := len(m.Components)
	e.writeMarkerHeader(sof, 8+3*n)
	e.write([]byte{8, byte(m.Height >> 8), byte(m.Height), byte(m.Width >> 8), byte(m.Width), byte(n)})
	for ci, c := range m.Components {
		e.write([]byte{c.ID, byte(c.H<<4 | c.V), byte(tq[ci])})
	}

	// DHT: luminance tables in slot 0, chrominance in slot 1.
	nSpecs := 4
	if n == 1 {
		nSpecs = 2
	}
	markerlen := 2
	for _, s := range e.specs[:nSpecs] {
		markerlen += 1 + 16 + len(s.value)
	}
	e.writeMarkerHeader(dhtMarker, markerlen)
	for i, s := range e.specs[:nSpecs] {
		e.writeByte("\x00\x10\x01\x11"[i])
		e.write(s.count[:])
		e.write(s.value)
	}

	// Scans.
	e.writeScans(m, func(comps []int) {
		e.writeMarkerHeader(sosMarker, 6+2*len(comps))
		e.writeByte(byte(len(comps)))
		for _, ci := range comps {
			sel := byte(0x00)
			if ci > 0 {
				sel = 0x11
			}
			e.write([]byte{m.Components[ci].ID, sel})
		}
		e.write([]byte{0x00, 0x3f, 0x00})
	})

	e.write([]byte{0xff, eoiMarker})
	if e.err != nil {
		return e.err
	}
	return e.w.Flush()
}

// optimalSpec builds a Huffman table, limited to 16-bit codes, for the given
// symbol frequencies. It follows section K.2 (figures K.1-K.4) as libjpeg's
// jpeg_gen_optimal_table does: freq[256] is a reserved symbol with frequency
// 1 so that no real symbol gets the all-ones code.
func optimalSpec(freq *[257]int64) huffmanSpec {
	used := false
	for _, n := range freq[:256] {
		used = used || n != 0
	}
	if !used {
		// An unused table still has to be valid: one code for symbol 0.
		return huffmanSpec{count: [16]byte{1}, value: []byte{0}}
	}
	var f [257]int64
	copy(f[:], freq[:])
	f[256] = 1
	var codesize [257]int
	var others [257]int
	for i := range others {
		others[i] = -1
	}
	for {
		// Find the smallest nonzero frequency c1, then the next smallest c2.
		c1, c2 := -1, -1
		var v int64 = 1 << 62
		for i := 0; i <= 256; i++ {
			if f[i] != 0 && f[i] <= v {
				v = f[i]
				c1 = i
			}
		}
		v = 1 << 62
		for i := 0; i <= 256; i++ {
			if f[i] != 0 && f[i] <= v && i != c1 {
				v = f[i]
				c2 = i
			}
		}
		if c2 < 0 {
			break
		}
		f[c1] += f[c2]
		f[c2] = 0
		codesize[c1]++
		for others[c1] >= 0 {
			c1 = others[c1]
			codesize[c1]++
		}
		others[c1] = c2
		codesize[c2]++
		for others[c2] >= 0 {
			c2 = others[c2]
			codesize[c2]++
		}
	}

	var bitsCount [33]int
	for i := 0; i <= 256; i++ {
		if codesize[i] > 0 {
			bitsCount[codesize[i]]++
		}
	}
	// Limit code lengths to 16 bits (figure K.3).
	for i := 32; i > 16; i-- {
		for bitsCount[i] > 0 {
			j := i - 2
			for bitsCount[j] == 0 {
				j--
			}
			bitsCount[i] -= 2
			bitsCount[i-1]++
			bitsCount[j+1] += 2
			bitsCount[j]--
		}
	}
	// Remove the reserved symbol's code (the longest one).
	i := 16
	for bitsCount[i] == 0 {
		i--
	}
	bitsCount[i]--

	var s huffmanSpec
	for k := 1; k <= 16; k++ {
		s.count[k-1] = byte(bitsCount[k])
	}
	// Symbols sorted by code size (figure K.4), ascending symbol within a size.
	for size := 1; size <= 32; size++ {
		for sym := 0; sym <= 255; sym++ {
			if codesize[sym] == size {
				s.value = append(s.value, byte(sym))
			}
		}
	}
	return s
}
