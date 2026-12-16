package main

import (
	"image"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/pableeee/steg/cursors"
	"github.com/pableeee/steg/steg"
)

// cursorWrite writes, through a real cursors.RNGCursor in row-major order over
// the R channel at 1 bit per channel, bit bits[i] into a pixel whose R value
// is vals[i], and returns the resulting R values. len(vals) must be a
// multiple of 8.
func cursorWrite(t *testing.T, vals, bits []uint8, opts ...cursors.Option) []uint8 {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, len(vals), 1))
	for i, v := range vals {
		img.Pix[4*i] = v
		img.Pix[4*i+3] = 255
	}
	cur, err := cursors.NewRNGCursor(img, opts...)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(bits); i += 8 {
		var b byte
		for k := 0; k < 8; k++ {
			b = b<<1 | bits[i+k]
		}
		if err := cur.WriteByte(b); err != nil {
			t.Fatal(err)
		}
	}
	out := make([]uint8, len(vals))
	for i := range out {
		out[i] = img.Pix[4*i]
	}
	return out
}

// allPairs returns every (value, bit) combination, 512 entries.
func allPairs() (vals, bits []uint8) {
	for v := 0; v < 256; v++ {
		for b := uint8(0); b < 2; b++ {
			vals = append(vals, uint8(v))
			bits = append(bits, b)
		}
	}
	return vals, bits
}

func TestWriteReplacementMatchesCursor(t *testing.T) {
	vals, bits := allPairs()
	got := cursorWrite(t, vals, bits)
	for i := range vals {
		want := writeReplacement(vals[i], bits[i], nil)
		if got[i] != want {
			t.Fatalf("v=%d bit=%d: cursor wrote %d, writeReplacement %d", vals[i], bits[i], got[i], want)
		}
		if want&1 != bits[i] || want&^1 != vals[i]&^1 {
			t.Fatalf("v=%d bit=%d: writeReplacement gave %d, changing more than bit 0", vals[i], bits[i], want)
		}
	}
}

func TestWriteMatchingMatchesCursor(t *testing.T) {
	vals, bits := allPairs()
	rng := rand.New(rand.NewPCG(1, 2))
	ups, downs := 0, 0
	// The cursor's directions are crypto-random, so compare the cursor and
	// the rule against the same invariants, and exactly where they are
	// deterministic (no change needed, or saturation).
	for trial := 0; trial < 50; trial++ {
		cur := cursorWrite(t, vals, bits, cursors.WithLSBMatching())
		for i := range vals {
			v, b := vals[i], bits[i]
			sim := writeMatching(v, b, rng)
			for _, x := range []struct {
				who string
				out uint8
			}{{"cursor", cur[i]}, {"writeMatching", sim}} {
				if x.out&1 != b {
					t.Fatalf("%s: v=%d bit=%d gave %d: bit 0 is not the message bit", x.who, v, b, x.out)
				}
				d := int(x.out) - int(v)
				switch {
				case v&1 == b && d != 0:
					t.Fatalf("%s: v=%d bit=%d changed to %d although bit 0 matched", x.who, v, b, x.out)
				case v&1 != b && d != 1 && d != -1:
					t.Fatalf("%s: v=%d bit=%d gave %d: change is not ±1", x.who, v, b, x.out)
				}
			}
			if v&1 == b || v == 0 || v == 255 {
				if cur[i] != sim {
					t.Fatalf("v=%d bit=%d: cursor %d, writeMatching %d", v, b, cur[i], sim)
				}
			}
			if v&1 != b && v != 0 && v != 255 {
				if sim > v {
					ups++
				} else {
					downs++
				}
			}
		}
	}
	if writeMatching(0, 1, rng) != 1 || writeMatching(255, 0, rng) != 254 {
		t.Fatal("saturation: 0 must go up to 1 and 255 down to 254")
	}
	if frac := float64(ups) / float64(ups+downs); math.Abs(frac-0.5) > 0.03 {
		t.Fatalf("writeMatching went up %.3f of the time, want about 0.5", frac)
	}
}

func TestEmbedSimCounts(t *testing.T) {
	const n = 64 * 64
	cover := make([]uint8, n)
	crng := rand.New(rand.NewPCG(3, 4))
	for i := range cover {
		cover[i] = uint8(crng.IntN(256))
	}
	cover[0], cover[1] = 0, 255 // saturated values somewhere in the plane
	orig := append([]uint8(nil), cover...)
	dst := make([]uint8, n)
	perm := make([]int32, n)
	for _, method := range []string{methodReplacement, methodMatching} {
		for _, rate := range []float64{0.0001, 0.05, 0.37, 1.0} {
			rng := rand.New(rand.NewChaCha8(deriveSeed("t", 1, method, rateKey(rate))))
			written, changed := embedSim(dst, cover, rate, ruleFor(method), rng, perm)
			if want := int(math.Round(rate * n)); written != want {
				t.Fatalf("%s @ %v: wrote %d positions, want %d", method, rate, written, want)
			}
			// The positions are distinct: perm[:written] has no duplicates.
			seen := make(map[int32]bool, written)
			for _, p := range perm[:written] {
				if seen[p] {
					t.Fatalf("%s @ %v: position %d chosen twice", method, rate, p)
				}
				seen[p] = true
			}
			diff := 0
			for i := range dst {
				if dst[i] == cover[i] {
					continue
				}
				diff++
				if !seen[int32(i)] {
					t.Fatalf("%s @ %v: unchosen position %d changed", method, rate, i)
				}
				d := int(dst[i]) - int(cover[i])
				if method == methodReplacement && dst[i]^cover[i] != 1 {
					t.Fatalf("replacement changed %d to %d", cover[i], dst[i])
				}
				if method == methodMatching && d != 1 && d != -1 {
					t.Fatalf("matching changed %d to %d", cover[i], dst[i])
				}
			}
			if diff != changed {
				t.Fatalf("%s @ %v: reported %d changes, counted %d", method, rate, changed, diff)
			}
			// About half the written positions change: binomial(written, 1/2).
			if written >= 200 {
				sd := math.Sqrt(float64(written)) / 2
				if math.Abs(float64(changed)-float64(written)/2) > 5*sd {
					t.Fatalf("%s @ %v: %d of %d changed, want about half", method, rate, changed, written)
				}
			}
			for i := range cover {
				if cover[i] != orig[i] {
					t.Fatal("embedSim modified the cover")
				}
			}
		}
	}
}

func TestEmbedSimDeterministic(t *testing.T) {
	cover := make([]uint8, 1000)
	for i := range cover {
		cover[i] = uint8(i * 7)
	}
	run := func() []uint8 {
		dst := make([]uint8, len(cover))
		rng := rand.New(rand.NewChaCha8(deriveSeed("embed", 9, "img.pgm", methodMatching, "0.4")))
		embedSim(dst, cover, 0.4, writeMatching, rng, make([]int32, len(cover)))
		return dst
	}
	a, b := run(), run()
	for i := range a {
		if a[i] != b[i] {
			t.Fatal("same seed gave different stego planes")
		}
	}
}

func TestPlanTool512(t *testing.T) {
	const w, h = 512, 512
	capacity := steg.CapacityForDims(w, h, 1, 1) // 32712
	want := map[float64]int{                     // requested rate -> block
		0.0035: 64, 0.0094: 256, 0.05: 2048, 0.1: 4096, 0.2: 8192, 0.4: 16384, 1.0: capacity + 4,
	}
	for rate, block := range want {
		p, err := planTool(w, h, rate)
		if err != nil {
			t.Fatal(err)
		}
		if p.block != block {
			t.Fatalf("rate %v: block %d, want %d", rate, p.block, block)
		}
		if got := float64(toolFraming+p.block) * 8 / (w * h); p.effRate != got {
			t.Fatalf("rate %v: effRate %v, want %v", rate, p.effRate, got)
		}
		if p.payloadLen > capacity {
			t.Fatalf("rate %v: payload %d exceeds capacity %d", rate, p.payloadLen, capacity)
		}
	}
}

// The tool method's measured changes agree with its planned rate: the encoder
// writes effRate × N bits, about half of which change a pixel, and every
// change is ±1 (LSB matching).
func TestEmbedToolMatchesPlan(t *testing.T) {
	const w, h = 256, 256
	cover := make([]uint8, w*h)
	crng := rand.New(rand.NewPCG(5, 6))
	for i := range cover {
		cover[i] = uint8(crng.IntN(256))
	}
	for _, rate := range []float64{0.1, 1.0} {
		plan, err := planTool(w, h, rate)
		if err != nil {
			t.Fatal(err)
		}
		dst := make([]uint8, len(cover))
		changed, err := embedTool(dst, cover, w, h, plan, rand.New(rand.NewPCG(7, 8)))
		if err != nil {
			t.Fatal(err)
		}
		for i := range dst {
			if d := int(dst[i]) - int(cover[i]); d < -1 || d > 1 {
				t.Fatalf("pixel %d changed by %d", i, d)
			}
		}
		bitsWritten := plan.effRate * w * h
		sd := math.Sqrt(bitsWritten) / 2
		if math.Abs(float64(changed)-bitsWritten/2) > 5*sd {
			t.Fatalf("rate %v (eff %v): %d changes, want about %.0f", rate, plan.effRate, changed, bitsWritten/2)
		}
	}
}

func TestPlanLayers512(t *testing.T) {
	const w, h = 512, 512
	capacity := steg.DeniableCapacityForDims(w, h, 1, 1)
	want := map[int]int{ // hidden payload -> block
		0: 64, 44: 64, 45: 128, 236: 256, 1004: 1024, 4076: 4096, 4077: 8192,
		hiddenMax: capacity + 4, capacity: capacity + 4,
	}
	for hidden, block := range want {
		p, err := planLayers(w, h, hidden, decoyMatch, 1)
		if err != nil {
			t.Fatal(err)
		}
		if p.block != block {
			t.Fatalf("hidden %d: block %d, want %d", hidden, p.block, block)
		}
		if got := float64(steg.LayerOverhead-4+p.block) * 8 / (w * h); p.effRate != got {
			t.Fatalf("hidden %d: effRate %v, want %v", hidden, p.effRate, got)
		}
	}
	if p, _ := planLayers(w, h, hiddenMax, hiddenMax, 1); p.hiddenLen != capacity || p.decoyLen != capacity {
		t.Fatalf("max: hidden %d, want the group capacity %d", p.hiddenLen, capacity)
	}
	if _, err := planLayers(w, h, capacity+1, 0, 1); err == nil {
		t.Fatal("a hidden payload larger than a group was accepted")
	}
}

// The hidden layer's block is the decoy's: the encoder pads the hidden block
// to the decoy's length, so a small hidden payload under a large decoy writes
// as much as the decoy.
func TestPlanLayersBlockFollowsDecoy(t *testing.T) {
	const w, h = 512, 512
	capacity := steg.DeniableCapacityForDims(w, h, 1, 1)
	for _, tc := range []struct{ hidden, decoy, block int }{
		{44, decoyMatch, 64}, {44, 40, 64}, {44, 45, 128}, {44, 4076, 4096},
		{44, hiddenMax, capacity + 4}, {1000, 600, 1024}, {1004, 4076, 4096},
		{4076, decoyMatch, 4096}, {hiddenMax, hiddenMax, capacity + 4},
	} {
		p, err := planLayers(w, h, tc.hidden, tc.decoy, 1)
		if err != nil {
			t.Fatal(err)
		}
		if p.block != tc.block {
			t.Fatalf("hidden %d, decoy %d: block %d, want %d", tc.hidden, tc.decoy, p.block, tc.block)
		}
		if got := float64(steg.LayerOverhead-4+tc.block) * 8 / (w * h); p.effRate != got {
			t.Fatalf("hidden %d, decoy %d: effRate %v, want %v", tc.hidden, tc.decoy, p.effRate, got)
		}
	}
}

// planLayers reports what the encoder writes: on a real steg.EncodeLayers,
// steg.LayerFootprint gives the pixels each layer's stream occupies, and both
// the hidden layer's and the decoy's match the planned block and rate.
func TestPlanLayersMatchesEncoder(t *testing.T) {
	const w, h = 256, 256
	cover := make([]uint8, w*h)
	crng := rand.New(rand.NewPCG(13, 14))
	for i := range cover {
		cover[i] = uint8(crng.IntN(256))
	}
	for _, tc := range []struct {
		hidden, decoy int
		opts          layerOpts
	}{
		{44, decoyMatch, layerOpts{channels: 1}},
		{44, 1004, layerOpts{channels: 1}},
		{44, hiddenMax, layerOpts{channels: 1}},
		{1000, 600, layerOpts{channels: 1}},
		{1020, decoyMatch, layerOpts{channels: 1}},
		{hiddenMax, hiddenMax, layerOpts{channels: 1}},
		{44, 4076, layerOpts{channels: 3}},
		{600, 2000, layerOpts{channels: 3, parallel: true}},
		{44, hiddenMax, layerOpts{channels: 2, parallel: true}},
	} {
		plan, err := planLayers(w, h, tc.hidden, tc.decoy, tc.opts.channels)
		if err != nil {
			t.Fatal(err)
		}
		dst := make([]uint8, len(cover))
		img, _, err := embedLayers(dst, cover, w, h, plan, tc.opts, rand.New(rand.NewPCG(3, 4)))
		if err != nil {
			t.Fatalf("%+v: %v", tc, err)
		}
		// A stream of s bytes at bpp bits per pixel occupies ceil(8s / bpp)
		// pixels of its group, from the group's first pixel.
		bpp := tc.opts.channels
		streamBits := (steg.LayerOverhead - 4 + plan.block) * 8
		wantPixels := (streamBits + bpp - 1) / bpp
		groups := map[int]bool{}
		for name, pass := range map[string][]byte{"hidden": hiddenPassword, "decoy": toolPassword} {
			group, pixels, err := steg.LayerFootprint(img, pass, 1, tc.opts.channels)
			if err != nil {
				t.Fatalf("%+v %s: %v", tc, name, err)
			}
			if len(pixels) != wantPixels {
				t.Fatalf("%+v: the %s layer occupies %d pixels, the plan's %d-byte block gives %d",
					tc, name, len(pixels), plan.block, wantPixels)
			}
			groups[group] = true
		}
		if !groups[0] || !groups[1] {
			t.Fatalf("%+v: layers in groups %v, want one in each", tc, groups)
		}
		if got := float64(streamBits) / (w * h); plan.effRate != got {
			t.Fatalf("%+v: effRate %v, the encoder wrote %v bits per pixel", tc, plan.effRate, got)
		}
	}
}

func TestPlanLayersDecoy(t *testing.T) {
	const w, h = 512, 512
	capacity := steg.DeniableCapacityForDims(w, h, 1, 1)
	for _, tc := range []struct{ hidden, decoy, want int }{
		{1020, decoyMatch, 1020}, {hiddenMax, decoyMatch, capacity},
		{44, hiddenMax, capacity}, {44, 40, 40}, {1000, 600, 600},
	} {
		p, err := planLayers(w, h, tc.hidden, tc.decoy, 1)
		if err != nil || p.decoyLen != tc.want {
			t.Fatalf("hidden %d, decoy %d: decoyLen %d, err %v; want %d", tc.hidden, tc.decoy, p.decoyLen, err, tc.want)
		}
	}
	if _, err := planLayers(w, h, 60, capacity+1, 1); err == nil {
		t.Fatal("a decoy larger than a group was accepted")
	}
	// A decoy in a smaller bucket than the hidden payload is rejected before
	// any encode, as steg.EncodeLayers would reject it.
	if _, err := planLayers(w, h, 1020, 500, 1); err == nil {
		t.Fatal("a decoy in a smaller bucket than the hidden payload was accepted")
	}
}

// planGrouped picks the bucket whose single-payload grouped stream (salt
// included) is closest to the rate, and embedGrouped decodes back.
func TestPlanAndEmbedGrouped(t *testing.T) {
	const w, h = 512, 512
	capacity := steg.DeniableCapacityForDims(w, h, 1, 1)
	for rate, block := range map[float64]int{
		0.0035: 64, 0.0094: 256, 0.0328: 1024, 0.1265: 4096, 0.4998: capacity + 4,
	} {
		p, err := planGrouped(w, h, rate)
		if err != nil || p.block != block {
			t.Fatalf("rate %v: block %d, err %v; want %d", rate, p.block, err, block)
		}
	}

	const sw, sh = 128, 128
	cover := make([]uint8, sw*sh)
	crng := rand.New(rand.NewPCG(5, 6))
	for i := range cover {
		cover[i] = uint8(crng.IntN(256))
	}
	p, err := planGrouped(sw, sh, 0.05)
	if err != nil {
		t.Fatal(err)
	}
	dst := make([]uint8, len(cover))
	if _, err := embedGrouped(dst, cover, sw, sh, p, rand.New(rand.NewPCG(7, 8))); err != nil {
		t.Fatal(err)
	}
	if got, err := steg.Decode(planeImage(dst, sw, sh), toolPassword, 1, 1); err != nil || len(got) != p.payloadLen {
		t.Fatalf("grouped plane: %d bytes, err %v; want %d", len(got), err, p.payloadLen)
	}
}

// The -layers embedders produce what they claim: the decoy-only plane decodes
// with the decoy password and nothing else, the layered plane decodes both
// payloads at their sizes, every change is ±1, and the changes agree with the
// planned stream sizes: both groups carry a stream of the hidden layer's size
// (the decoy matches it), and a decoy-only plane carries its decoy's stream
// twice (the decoy and the chaff). planeImage rebuilds the image from the R
// plane, which is all that carries the payload at 1 channel.
func TestEmbedLayersMatchesPlan(t *testing.T) {
	const w, h, decoyLen = 256, 256, 40
	cover := make([]uint8, w*h)
	crng := rand.New(rand.NewPCG(9, 10))
	for i := range cover {
		cover[i] = uint8(crng.IntN(256))
	}
	// Salt (128 bits) plus two streams of the given block; about half of the
	// written bits change a pixel.
	checkChanges := func(what string, changed, block int) {
		t.Helper()
		bits := 128 + 2*float64(steg.LayerOverhead-4+block)*8
		sd := math.Sqrt(bits) / 2
		if math.Abs(float64(changed)-bits/2) > 5*sd {
			t.Fatalf("%s: %d changes, want about %.0f", what, changed, bits/2)
		}
	}

	neg := make([]uint8, len(cover))
	_, changed, err := embedDecoy(neg, cover, w, h, decoyLen, layerOpts{channels: 1}, rand.New(rand.NewPCG(1, 2)))
	if err != nil {
		t.Fatal(err)
	}
	checkChanges("decoy only", changed, steg.MinPaddedBlock)
	if got, err := steg.Decode(planeImage(neg, w, h), toolPassword, 1, 1); err != nil || len(got) != decoyLen {
		t.Fatalf("decoy-only plane: decoy %d bytes, err %v", len(got), err)
	}
	if _, err := steg.Decode(planeImage(neg, w, h), hiddenPassword, 1, 1); err == nil {
		t.Fatal("decoy-only plane decodes with the hidden password")
	}

	for _, hidden := range []int{60, 1020, hiddenMax} {
		plan, err := planLayers(w, h, hidden, decoyMatch, 1)
		if err != nil {
			t.Fatal(err)
		}
		dst := make([]uint8, len(cover))
		_, changed, err := embedLayers(dst, cover, w, h, plan, layerOpts{channels: 1}, rand.New(rand.NewPCG(3, 4)))
		if err != nil {
			t.Fatal(err)
		}
		for i := range dst {
			if d := int(dst[i]) - int(cover[i]); d < -1 || d > 1 {
				t.Fatalf("hidden %d: pixel %d changed by %d", hidden, i, d)
			}
		}
		m := planeImage(dst, w, h)
		if got, err := steg.Decode(m, toolPassword, 1, 1); err != nil || len(got) != plan.decoyLen {
			t.Fatalf("hidden %d: decoy %d bytes, err %v", hidden, len(got), err)
		}
		if got, err := steg.Decode(m, hiddenPassword, 1, 1); err != nil || len(got) != plan.hiddenLen {
			t.Fatalf("hidden %d: hidden %d bytes, err %v", hidden, len(got), err)
		}
		checkChanges("layers", changed, plan.block)
	}
}

// With -layer-channels and -parallel the embedders still produce what they
// claim, checked on the returned image (at more than one channel the R plane
// alone does not carry the streams): the decoy-only image decodes with the
// decoy password and nothing else, the layered one decodes both payloads,
// and dst is the image's R plane.
func TestEmbedLayersOptions(t *testing.T) {
	const w, h = 128, 128
	cover := make([]uint8, w*h)
	crng := rand.New(rand.NewPCG(11, 12))
	for i := range cover {
		cover[i] = uint8(crng.IntN(256))
	}
	for _, opts := range []layerOpts{{1, true}, {3, false}, {3, true}} {
		plan, err := planLayers(w, h, 600, decoyMatch, opts.channels)
		if err != nil {
			t.Fatal(err)
		}
		neg := make([]uint8, len(cover))
		img, _, err := embedDecoy(neg, cover, w, h, plan.decoyLen, opts, rand.New(rand.NewPCG(1, 2)))
		if err != nil {
			t.Fatalf("%+v decoy: %v", opts, err)
		}
		if got, err := steg.Decode(img, toolPassword, 1, opts.channels); err != nil || len(got) != plan.decoyLen {
			t.Fatalf("%+v decoy only: decoy %d bytes, err %v", opts, len(got), err)
		}
		if _, err := steg.Decode(img, hiddenPassword, 1, opts.channels); err == nil {
			t.Fatalf("%+v: decoy-only image decodes with the hidden password", opts)
		}
		dst := make([]uint8, len(cover))
		img, _, err = embedLayers(dst, cover, w, h, plan, opts, rand.New(rand.NewPCG(3, 4)))
		if err != nil {
			t.Fatalf("%+v layers: %v", opts, err)
		}
		for i := range dst {
			if dst[i] != img.Pix[4*i] {
				t.Fatalf("%+v: dst[%d] is not the R plane", opts, i)
			}
		}
		if got, err := steg.Decode(img, toolPassword, 1, opts.channels); err != nil || len(got) != plan.decoyLen {
			t.Fatalf("%+v: decoy %d bytes, err %v", opts, len(got), err)
		}
		if got, err := steg.Decode(img, hiddenPassword, 1, opts.channels); err != nil || len(got) != plan.hiddenLen {
			t.Fatalf("%+v: hidden %d bytes, err %v", opts, len(got), err)
		}
	}
}
