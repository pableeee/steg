package stegjpeg

import (
	"fmt"
	"image"
	"image/color"
	mrand "math/rand/v2"
	"testing"

	"github.com/pableeee/steg/jpegdct"
)

// darkTexture is a synthetic picture whose textured areas sit next to the
// clipping limit: a dark gradient with low-frequency noise. Encodes on it
// leave junk MCUs most of the time.
func darkTexture(w, h int, seed uint64) image.Image {
	const (
		lo, span, amp = 8, 40, 8
		cell          = 4
	)
	r := mrand.New(mrand.NewPCG(seed, 77))
	gw, gh := w/cell+2, h/cell+2
	noise := make([]int, gw*gh)
	for i := range noise {
		noise[i] = r.IntN(2*amp+1) - amp
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := lo + x*span/w + noise[(y/cell)*gw+x/cell]
			v = min(max(v, 0), 255)
			img.Set(x, y, color.RGBA{uint8(v), uint8(v), uint8(v), 255})
		}
	}
	return img
}

// diffCoefs counts the quantized coefficients that differ between a and b,
// in the luma component and in the others.
func diffCoefs(a, b *jpegdct.Image) (luma, chroma int) {
	for ci := range a.Components {
		for bi := range a.Components[ci].Blocks {
			x, y := &a.Components[ci].Blocks[bi], &b.Components[ci].Blocks[bi]
			for k := range x {
				if x[k] == y[k] {
					continue
				}
				if ci == 0 {
					luma++
				} else {
					chroma++
				}
			}
		}
	}
	return luma, chroma
}

// TestChangedCountsJunkMCUs checks that EncodeInfo.Changed is the number of
// luma coefficients that differ between the carrier and the stego image, also
// when the encoder leaves junk MCUs: those keep the changes of the attempt
// that made them clip, which the last pass does not write again.
func TestChangedCountsJunkMCUs(t *testing.T) {
	carrier, err := PrepareImage(darkTexture(384, 256, 12))
	if err != nil {
		t.Fatal(err)
	}
	junkSeen := 0
	for i := 0; i < 8; i++ {
		pass := []byte(fmt.Sprintf("changed-%d", i))
		stego, info, err := Encode(carrier, randomPayload(84, uint64(i)), pass)
		if err != nil {
			t.Logf("password %d: %v", i, err)
			continue
		}
		luma, chroma := diffCoefs(carrier, stego)
		if chroma != 0 {
			t.Errorf("password %d: %d chroma coefficients changed", i, chroma)
		}
		if info.JunkMCUs > 0 {
			junkSeen++
		}
		if luma != info.Changed {
			t.Errorf("password %d: Changed = %d, but %d coefficients differ from the carrier (junk MCUs: %d)",
				i, info.Changed, luma, info.JunkMCUs)
		}
	}
	if junkSeen == 0 {
		t.Fatal("no encode left junk MCUs: the test does not cover the case")
	}
}
