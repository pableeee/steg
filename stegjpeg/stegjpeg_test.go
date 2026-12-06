package stegjpeg

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/pableeee/steg/jpegdct"
)

// texture returns a w x h image with gradients, edges and noise: enough
// usable coefficients for a few hundred bytes. gray selects *image.Gray.
func texture(w, h int, seed uint64, gray bool) image.Image {
	r := rand.New(rand.NewPCG(seed, 9))
	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			base := 60 + (x*120)/w + (y*60)/h
			if ((x/23)+(y/17))%2 == 0 {
				base += 30
			}
			n := r.IntN(50) - 25
			rgba.Set(x, y, color.RGBA{uint8(base + n), uint8(base/2 + 40 + n/2), uint8(200 - base/2 + n), 255})
		}
	}
	if !gray {
		return rgba
	}
	g := image.NewGray(rgba.Bounds())
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			g.Set(x, y, rgba.At(x, y))
		}
	}
	return g
}

func randomPayload(n int, seed uint64) []byte {
	r := rand.New(rand.NewPCG(seed, 1))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.IntN(256))
	}
	return b
}

// writeRead encodes m to bytes and decodes it again, as the file would be.
func writeRead(t *testing.T, m *jpegdct.Image) *jpegdct.Image {
	t.Helper()
	var buf bytes.Buffer
	if err := jpegdct.Encode(&buf, m, &jpegdct.Options{OptimizeHuffman: true}); err != nil {
		t.Fatal(err)
	}
	out, err := jpegdct.Decode(&buf)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestRoundTripAndChannel: a payload of a third of the capacity decodes from the
// written file and after one and two simulated channel passes, for colour
// and grayscale sources, and a 1-component carrier.
func TestRoundTripAndChannel(t *testing.T) {
	cases := []struct {
		name    string
		carrier func() (*jpegdct.Image, error)
	}{
		{"colour", func() (*jpegdct.Image, error) { return PrepareImage(texture(400, 304, 1, false)) }},
		{"gray-source", func() (*jpegdct.Image, error) { return PrepareImage(texture(333, 250, 2, true)) }},
		{"one-component", func() (*jpegdct.Image, error) { return jpegdct.FromImage(texture(320, 240, 3, true), Quality) }},
		{"large", func() (*jpegdct.Image, error) { return PrepareImage(texture(1500, 1100, 4, false)) }},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			carrier, err := tc.carrier()
			if err != nil {
				t.Fatal(err)
			}
			capacity, err := Capacity(carrier)
			if err != nil {
				t.Fatal(err)
			}
			if capacity < 100 {
				t.Fatalf("capacity %d too small for the test", capacity)
			}
			// A third of the capacity: at half, the synthetic gray-source
			// carrier (far from a channel fixed point) used 92-110 of the
			// 112 parity bytes after one pass, and whether it decoded
			// depended on the password's layout.
			payload := randomPayload(capacity/3, uint64(i))
			pass := []byte("correct horse")
			stego, info, err := Encode(carrier, payload, pass)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%dx%d capacity %d, payload %d: %+v", carrier.Width, carrier.Height, capacity, len(payload), info)
			m := writeRead(t, stego)
			for pass2 := 0; pass2 <= 2; pass2++ {
				got, dinfo, err := Decode(m, pass)
				if err != nil {
					t.Fatalf("after %d channel passes: %v", pass2, err)
				}
				if !bytes.Equal(got, payload) {
					t.Fatalf("after %d channel passes: wrong payload", pass2)
				}
				t.Logf("after %d passes: RS budget max %d of %d", pass2, dinfo.MaxBudget, dinfo.Parity)
				if m, err = Channel(m); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// TestShortCodewords: payloads at the edges of every short bucket use the
// expected codeword shape (the smallest bucket that holds payload +
// Overhead, else full codewords) and decode after the file round trip and
// one simulated channel pass.
func TestShortCodewords(t *testing.T) {
	carrier, err := PrepareImage(texture(640, 480, 11, false))
	if err != nil {
		t.Fatal(err)
	}
	type want struct {
		size int
		sh   cwShape
		ncw  int
	}
	cases := []want{{0, shortShapes[0], 1}}
	for i, sh := range shortShapes {
		next := fullShape
		if i+1 < len(shortShapes) {
			next = shortShapes[i+1]
		}
		cases = append(cases, want{sh.k - Overhead, sh, 1}, want{sh.k - Overhead + 1, next, 1})
	}
	cases = append(cases, want{rsK - Overhead, fullShape, 1}, want{rsK - Overhead + 1, fullShape, 2})
	pass := []byte("short")
	for _, tc := range cases {
		size := tc.size
		payload := randomPayload(size, uint64(size))
		stego, info, err := Encode(carrier, payload, pass)
		if err != nil {
			t.Fatalf("%d bytes: %v", size, err)
		}
		sh, ncw := tc.sh, tc.ncw
		if info.K != sh.k || info.Parity != sh.p || info.Codewords != ncw {
			t.Fatalf("%d bytes: EncodeInfo %d+%d x %d, want %d+%d x %d", size, info.K, info.Parity, info.Codewords, sh.k, sh.p, ncw)
		}
		m, err := Channel(writeRead(t, stego))
		if err != nil {
			t.Fatal(err)
		}
		got, dinfo, err := Decode(m, pass)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("%d bytes: not decoded (%v)", size, err)
		}
		if dinfo.K != sh.k || dinfo.Parity != sh.p {
			t.Fatalf("%d bytes: decoded as %d+%d, want %d+%d", size, dinfo.K, dinfo.Parity, sh.k, sh.p)
		}
		t.Logf("%3d bytes: %d x (%d+%d), %d changes, RS budget max %d of %d", size, ncw, sh.k, sh.p, info.Changed, dinfo.MaxBudget, dinfo.Parity)
	}
}

func TestEmptyPayload(t *testing.T) {
	carrier, err := PrepareImage(texture(256, 256, 5, false))
	if err != nil {
		t.Fatal(err)
	}
	stego, _, err := Encode(carrier, nil, []byte("p"))
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := Decode(stego, []byte("p"))
	if err != nil || len(got) != 0 {
		t.Fatalf("got %d bytes, %v", len(got), err)
	}
}

func TestWrongPassword(t *testing.T) {
	carrier, err := PrepareImage(texture(300, 200, 6, false))
	if err != nil {
		t.Fatal(err)
	}
	stego, _, err := Encode(carrier, []byte("secret message"), []byte("right"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Decode(stego, []byte("wrong")); !errors.Is(err, ErrNothingFound) {
		t.Fatalf("wrong password: got %v", err)
	}
	// A carrier without payload finds nothing either.
	if _, _, err := Decode(carrier, []byte("right")); !errors.Is(err, ErrNothingFound) {
		t.Fatalf("clean carrier: got %v", err)
	}
}

func TestPayloadTooLarge(t *testing.T) {
	carrier, err := PrepareImage(texture(320, 240, 7, false))
	if err != nil {
		t.Fatal(err)
	}
	before := carrier.Clone()
	_, _, err = Encode(carrier, make([]byte, 100000), []byte("p"))
	var tooLarge *PayloadTooLargeError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("got %v, want PayloadTooLargeError", err)
	}
	for i := range carrier.Components {
		for b := range carrier.Components[i].Blocks {
			if carrier.Components[i].Blocks[b] != before.Components[i].Blocks[b] {
				t.Fatal("Encode modified the carrier")
			}
		}
	}
}

// TestStegoKeepsWetMask: what the receiver computes on the stego equals
// the sender's final mask (Encode settles it), so the stream is read in
// sync without any channel.
func TestStegoKeepsWetMask(t *testing.T) {
	carrier, err := PrepareImage(texture(480, 320, 8, false))
	if err != nil {
		t.Fatal(err)
	}
	capacity, _ := Capacity(carrier)
	stego, info, err := Encode(carrier, randomPayload(capacity*9/10, 8), []byte("p"))
	if err != nil {
		t.Fatal(err)
	}
	g := newWetGrid(stego)
	if got := countTrue(g.compute(stego.Components[0].Blocks)); got != info.WetMCUs {
		t.Fatalf("receiver sees %d wet MCUs, sender settled on %d", got, info.WetMCUs)
	}
	// Only luma changes, and only in slot positions, by at most 1 in |c|.
	for ci := 1; ci < len(stego.Components); ci++ {
		for b := range stego.Components[ci].Blocks {
			if stego.Components[ci].Blocks[b] != carrier.Components[ci].Blocks[b] {
				t.Fatal("chroma changed")
			}
		}
	}
	isSlot := map[int]bool{}
	for _, k := range slots {
		isSlot[k] = true
	}
	for b := range stego.Components[0].Blocks {
		x, y := &carrier.Components[0].Blocks[b], &stego.Components[0].Blocks[b]
		for k := 0; k < 64; k++ {
			if x[k] == y[k] {
				continue
			}
			d := abs32(y[k]) - abs32(x[k])
			if !isSlot[k] || (d != 1 && d != -1) || abs32(x[k]) < minAbs || abs32(y[k]) < minAbs || (x[k] < 0) != (y[k] < 0) {
				t.Fatalf("block %d coef %d: %d -> %d", b, k, x[k], y[k])
			}
		}
	}
}

func TestSlots(t *testing.T) {
	if len(slots) != 14 {
		t.Fatalf("%d slots", len(slots))
	}
	want := []int{1, 8, 2, 9, 16, 3, 10, 17, 24, 4, 11, 18, 25, 32}
	for i := range want {
		if slots[i] != want[i] {
			t.Fatalf("slots = %v, want %v", slots, want)
		}
	}
}

// TestSlotOrder checks the keyed slot order of segments: it depends on the
// key and the positions only (values that keep a coefficient usable do not
// move anything), blocks keep their segment order, a block's usable slots
// come in a keyed order that spreads over the band, and a coefficient that
// turns unusable shifts only the later ones.
func TestSlotOrder(t *testing.T) {
	const nb = 64
	blocks := make([]jpegdct.Block, nb)
	for b := range blocks {
		for _, k := range slots {
			blocks[b][k] = 5
		}
	}
	m := &jpegdct.Image{Width: 64, Height: 64, Components: []jpegdct.Component{
		{ID: 1, H: 1, V: 1, BlocksW: 8, BlocksH: 8, Blocks: blocks}}}
	for i := range m.Components[0].Quant {
		m.Components[0].Quant[i] = 1
	}
	g := newWetGrid(m)
	dry := make([]bool, g.mw*g.mh)
	var kb, ks [32]byte
	kb[0], ks[0] = 1, 2
	lay := newLayout(nb, kb, ks)
	segs := segments(blocks, lay, dry, g, 16)

	// Same positions, other usable values: same lists.
	other := append([]jpegdct.Block(nil), blocks...)
	for b := range other {
		for i, k := range slots {
			other[b][k] = int32(-2 - (b+i)%7)
		}
	}
	if !slices.EqualFunc(segs, segments(other, lay, dry, g, 16), slices.Equal) {
		t.Fatal("slot order depends on coefficient values")
	}

	// Blocks in segment order, each block's 14 slots contiguous; the first
	// slot of a block is spread over the band.
	first := map[int32]int{}
	for s, lst := range segs {
		if len(lst) != 16*len(slots) {
			t.Fatalf("segment %d: %d coefficients", s, len(lst))
		}
		for i, ref := range lst {
			if want := lay.order[s*16+i/len(slots)]; uint32(ref/64) != want {
				t.Fatalf("segment %d position %d: block %d, want %d", s, i, ref/64, want)
			}
			if i%len(slots) == 0 {
				first[ref%64]++
			}
		}
	}
	if len(first) < len(slots)/2 {
		t.Errorf("first slot of a block takes only %d distinct frequencies: %v", len(first), first)
	}
	var ks2 [32]byte
	ks2[0] = 3
	if slices.EqualFunc(segs, segments(blocks, newLayout(nb, kb, ks2), dry, g, 16), slices.Equal) {
		t.Error("slot key does not change the order")
	}

	// A coefficient turning unusable removes itself and shifts only the
	// coefficients after it.
	ref := segs[1][20]
	cut := append([]jpegdct.Block(nil), blocks...)
	cut[ref/64][ref%64] = 1
	got := segments(cut, lay, dry, g, 16)[1]
	want := slices.Delete(slices.Clone(segs[1]), 20, 21)
	if !slices.Equal(got, want) {
		t.Error("an unusable coefficient changed more than the positions after it")
	}
}

// exifJPEG builds a JPEG with an EXIF APP1 carrying the given orientation.
func exifJPEG(t *testing.T, img image.Image, orientation uint16, bigEndian bool) []byte {
	t.Helper()
	var plain bytes.Buffer
	if err := jpeg.Encode(&plain, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	put16 := func(b []byte, v uint16) {
		if bigEndian {
			b[0], b[1] = byte(v>>8), byte(v)
		} else {
			b[0], b[1] = byte(v), byte(v>>8)
		}
	}
	tiff := make([]byte, 8+2+12+4)
	if bigEndian {
		copy(tiff, "MM\x00\x2a\x00\x00\x00\x08")
	} else {
		copy(tiff, "II\x2a\x00\x08\x00\x00\x00")
	}
	put16(tiff[8:], 1)       // one entry
	put16(tiff[10:], 0x0112) // orientation
	put16(tiff[12:], 3)      // SHORT
	if bigEndian {
		copy(tiff[14:], []byte{0, 0, 0, 1})
	} else {
		copy(tiff[14:], []byte{1, 0, 0, 0})
	}
	put16(tiff[18:], orientation)
	app1 := append([]byte("Exif\x00\x00"), tiff...)
	n := len(app1) + 2
	out := append([]byte{0xff, 0xd8, 0xff, 0xe1, byte(n >> 8), byte(n)}, app1...)
	return append(out, plain.Bytes()[2:]...)
}

func TestExifOrientation(t *testing.T) {
	// A 3x2 image with distinct corners.
	src := image.NewRGBA(image.Rect(0, 0, 3, 2))
	for i := range src.Pix {
		src.Pix[i] = 255
	}
	src.Set(0, 0, color.RGBA{255, 0, 0, 255})
	for _, be := range []bool{false, true} {
		for o := uint16(1); o <= 8; o++ {
			data := exifJPEG(t, src, o, be)
			if got := exifOrientation(data); got != int(o) {
				t.Fatalf("orientation %d (big endian %v): parsed %d", o, be, got)
			}
		}
	}
	// Where the top-left red pixel ends up, and the size, per orientation.
	want := map[int]struct{ x, y, w, h int }{
		1: {0, 0, 3, 2}, 2: {2, 0, 3, 2}, 3: {2, 1, 3, 2}, 4: {0, 1, 3, 2},
		5: {0, 0, 2, 3}, 6: {1, 0, 2, 3}, 7: {1, 2, 2, 3}, 8: {0, 2, 2, 3},
	}
	for o, w := range want {
		out := applyOrientation(src, o)
		if out.Bounds().Dx() != w.w || out.Bounds().Dy() != w.h {
			t.Fatalf("orientation %d: size %v", o, out.Bounds())
		}
		if r, g, _, _ := out.At(w.x, w.y).RGBA(); r != 0xffff || g != 0 {
			t.Fatalf("orientation %d: red pixel not at (%d,%d)", o, w.x, w.y)
		}
	}
	if exifOrientation([]byte("not a jpeg")) != 1 {
		t.Fatal("non-JPEG should give 1")
	}
	// Prepare applies it: a 60x40 image with orientation 6 becomes 40x60.
	data := exifJPEG(t, texture(64, 40, 1, false), 6, false)
	m, err := Prepare(data)
	if err != nil {
		t.Fatal(err)
	}
	if m.Width != 40 || m.Height != 64 {
		t.Fatalf("prepared %dx%d, want 40x64", m.Width, m.Height)
	}
}

func TestPrepareResizes(t *testing.T) {
	m, err := PrepareImage(texture(2000, 1000, 1, false))
	if err != nil {
		t.Fatal(err)
	}
	if m.Width != 1280 || m.Height != 640 {
		t.Fatalf("got %dx%d", m.Width, m.Height)
	}
	if len(m.Components) != 3 || m.Components[0].H != 2 || m.Components[0].V != 2 {
		t.Fatal("want 4:2:0")
	}
}
