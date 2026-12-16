package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"image"
	"math"
	"math/rand/v2"
	"strconv"

	"github.com/pableeee/steg/steg"
)

// Embedding methods.
const (
	methodReplacement = "replacement" // simulated LSB replacement
	methodMatching    = "matching"    // simulated LSB matching (±1)
	methodTool        = "tool"        // the real steg.Encode, 1 channel × 1 bit
	methodGrouped     = "grouped"     // the real steg.EncodeDeniable (grouped layout), 1 channel × 1 bit
	methodLayers      = "layers"      // -layers mode: decoy only vs decoy + hidden (grouped layout)
)

var knownMethods = []string{methodReplacement, methodMatching, methodTool, methodGrouped}

// writeRule writes message bit (0 or 1) into the cover value v and returns the
// stego value. rng supplies any randomness the rule needs.
type writeRule func(v, bit uint8, rng *rand.Rand) uint8

// writeReplacement is LSB replacement: bit 0 is set to the message bit and
// nothing else changes. It matches a cursors.RNGCursor without
// WithLSBMatching at 1 bit per channel.
func writeReplacement(v, bit uint8, _ *rand.Rand) uint8 {
	return v&^1 | bit&1
}

// writeMatching is LSB matching: v is left alone when its bit 0 already equals
// the message bit; otherwise it moves by +1 or −1 with equal probability, only
// up at 0 and only down at 255. It matches a cursors.RNGCursor with
// WithLSBMatching at 1 bit per channel, which draws its directions from its
// own generator; here they come from rng. A random bit is consumed only when
// a change is needed.
func writeMatching(v, bit uint8, rng *rand.Rand) uint8 {
	if v&1 == bit&1 {
		return v
	}
	switch v {
	case 0:
		return 1
	case 255:
		return 254
	}
	if rng.Uint64()&1 == 1 {
		return v + 1
	}
	return v - 1
}

func ruleFor(method string) writeRule {
	switch method {
	case methodReplacement:
		return writeReplacement
	case methodMatching:
		return writeMatching
	}
	return nil
}

// deriveSeed hashes a domain label, the run seed and any further parts into a
// ChaCha8 seed. Every random stream in the benchmark comes from here, keyed by
// what it is for, so streams are independent of each other and of the order
// in which workers happen to run.
func deriveSeed(label string, seed int64, parts ...string) [32]byte {
	h := sha256.New()
	h.Write([]byte("stegbench/" + label))
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], uint64(seed))
	h.Write(b[:])
	for _, p := range parts {
		binary.LittleEndian.PutUint64(b[:], uint64(len(p)))
		h.Write(b[:])
		h.Write([]byte(p))
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func rateKey(rate float64) string { return strconv.FormatFloat(rate, 'g', -1, 64) }

// embedSim simulates embedding at rate bits per pixel into cover, writing the
// stego plane to dst (len(dst) == len(cover)). It picks round(rate × N)
// distinct positions uniformly at random (a partial Fisher-Yates shuffle over
// perm, a caller-provided scratch slice of length N whose contents are
// overwritten), draws a uniform message bit for each, and applies rule. It
// returns the number of positions written and the number of values changed.
func embedSim(dst, cover []uint8, rate float64, rule writeRule, rng *rand.Rand, perm []int32) (written, changed int) {
	n := len(cover)
	copy(dst, cover)
	k := int(math.Round(rate * float64(n)))
	if k > n {
		k = n
	}
	for i := range perm[:n] {
		perm[i] = int32(i)
	}
	var bits uint64
	left := 0
	for i := 0; i < k; i++ {
		j := i + rng.IntN(n-i)
		perm[i], perm[j] = perm[j], perm[i]
		pos := perm[i]
		if left == 0 {
			bits, left = rng.Uint64(), 64
		}
		bit := uint8(bits & 1)
		bits >>= 1
		left--
		v := cover[pos]
		nv := rule(v, bit, rng)
		dst[pos] = nv
		if nv != v {
			changed++
		}
	}
	return k, changed
}

// toolPassword is the fixed password the tool method encodes with.
var toolPassword = []byte("stegbench-fixed-password")

// Framing written by the encoder around the padded block: 16-byte salt,
// 4-byte container length, 32-byte HMAC tag. The padded block itself already
// contains the 4-byte real-length prefix. Together with that prefix these
// make up steg.Overhead (full layout).
const toolFraming = 16 + 4 + 32

// toolPlan is how the tool method embeds into a w × h plane for a requested
// rate: the payload length to pass to steg.Encode and the bits per pixel the
// encoder then writes.
type toolPlan struct {
	payloadLen int
	block      int     // padded block: real-length prefix + payload + padding
	effRate    float64 // (toolFraming + block) × 8 / N
}

// planTool picks the payload size whose padded block gives the embedding rate
// closest to rate. Bounded padding makes the block a power-of-two bucket of
// at least steg.MinPaddedBlock bytes, or the whole capacity (CapacityBytes + 4) when the
// bucket would not fit; so only those block sizes are reachable, and the
// payload chosen for a bucket B is the largest it holds, B − 4 −
// steg.AuthTagSize bytes (every block keeps room for a sender tag), for the
// full capacity CapacityBytes. Ties go to the smaller block.
func planTool(w, h int, rate float64) (toolPlan, error) {
	capacity := steg.CapacityForDims(w, h, 1, 1)
	if capacity <= 0 {
		return toolPlan{}, fmt.Errorf("image %dx%d too small for the tool method", w, h)
	}
	n := float64(w) * float64(h)
	eff := func(block int) float64 { return float64(toolFraming+block) * 8 / n }

	// Candidates in increasing block size; a strictly closer one replaces the
	// current best, so ties keep the smaller block.
	full := capacity + 4
	var cands []toolPlan
	for b := steg.MinPaddedBlock; b < full; b <<= 1 {
		cands = append(cands, toolPlan{payloadLen: b - 4 - steg.AuthTagSize, block: b, effRate: eff(b)})
	}
	cands = append(cands, toolPlan{payloadLen: capacity, block: full, effRate: eff(full)})
	best := cands[0]
	for _, c := range cands[1:] {
		if math.Abs(c.effRate-rate) < math.Abs(best.effRate-rate) {
			best = c
		}
	}
	return best, nil
}

// embedTool runs the real encoder: the plane goes into R, G and B of an RGBA
// image (alpha 255), steg.Encode hides a random payload of plan.payloadLen
// bytes with 1 channel (R) × 1 bit, and the R plane is copied to dst. Only R
// is written by the encoder, so G and B are irrelevant to the result. The
// payload comes from rng; the salt and the ±1 directions come from
// crypto/rand inside the encoder, so the output is not reproducible.
func embedTool(dst, cover []uint8, w, h int, plan toolPlan, rng *rand.Rand) (changed int, err error) {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i, v := range cover {
		img.Pix[4*i] = v
		img.Pix[4*i+1] = v
		img.Pix[4*i+2] = v
		img.Pix[4*i+3] = 255
	}
	payload := make([]byte, plan.payloadLen)
	for i := range payload {
		payload[i] = byte(rng.Uint32())
	}
	if err := steg.Encode(img, toolPassword, bytes.NewReader(payload), 1, 1); err != nil {
		return 0, err
	}
	for i := range dst {
		dst[i] = img.Pix[4*i]
		if dst[i] != cover[i] {
			changed++
		}
	}
	return changed, nil
}

// hiddenPassword is the fixed password of the hidden layer in -layers mode;
// the decoy uses toolPassword.
var hiddenPassword = []byte("stegbench-hidden-password")

// hiddenMax in config.hidden stands for the largest hidden payload a group
// holds (steg.DeniableCapacityForDims).
const hiddenMax = -1

// decoyMatch in config.decoy makes each row's decoy as large as its hidden
// payload, so both share a padding bucket (the encoder requires the decoy's
// bucket to be at least the hidden payload's).
const decoyMatch = -2

// layersPlan is one hidden-payload size of the -layers mode.
type layersPlan struct {
	hiddenLen int
	decoyLen  int
	block     int     // the block written for the hidden layer: the decoy's padded block
	effRate   float64 // hidden layer's stream (steg.LayerOverhead - 4 + block) × 8 / N
}

// groupBlock is the padded block the grouped encoder writes for a
// payloadLen-byte payload in a group of the given capacity.
func groupBlock(payloadLen, capacity int) int {
	return steg.PaddedBlockSize(payloadLen, capacity)
}

// layerOpts are the -layers encoder settings: channels at 1 bit each
// (-layer-channels) and whether the parallel encoders write the image
// (-parallel).
type layerOpts struct {
	channels int
	parallel bool
}

// planLayers resolves a -hidden entry (a byte count or hiddenMax) and the
// -decoy setting (a byte count, hiddenMax or decoyMatch) for a w × h plane at
// channels × 1 bit: the payload lengths, the block the encoder writes for the
// hidden layer and the rate of the hidden layer alone, in bits per pixel. The
// encoder pads the hidden block to the decoy's block length, so that block is
// the decoy's, not the hidden payload's own bucket: with -decoy match they
// are the same, with a larger decoy (a byte count or max) the hidden layer
// writes as much as the decoy does. A grouped stream is the container length,
// the block (which holds the real-length prefix) and the tag, so its size is
// steg.LayerOverhead - 4 + block; it has no salt of its own.
func planLayers(w, h, hidden, decoy, channels int) (layersPlan, error) {
	capacity := steg.DeniableCapacityForDims(w, h, 1, channels)
	if capacity <= 0 {
		return layersPlan{}, fmt.Errorf("image %dx%d too small for -layers", w, h)
	}
	if hidden == hiddenMax {
		hidden = capacity
	}
	if hidden < 0 || hidden > capacity {
		return layersPlan{}, fmt.Errorf("hidden payload of %d bytes does not fit a group of %dx%d (capacity %d)",
			hidden, w, h, capacity)
	}
	switch decoy {
	case decoyMatch:
		decoy = hidden
	case hiddenMax:
		decoy = capacity
	}
	if decoy < 0 || decoy > capacity {
		return layersPlan{}, fmt.Errorf("decoy of %d bytes does not fit a group of %dx%d (capacity %d)",
			decoy, w, h, capacity)
	}
	if err := steg.CheckLayers(image.Rect(0, 0, w, h), decoy, hidden, 1, channels, false); err != nil {
		return layersPlan{}, err
	}
	// CheckLayers guarantees the decoy's block is at least the hidden
	// payload's; the encoder pads the hidden block up to it.
	block := max(groupBlock(hidden, capacity), groupBlock(decoy, capacity))
	n := float64(w) * float64(h)
	return layersPlan{
		hiddenLen: hidden,
		decoyLen:  decoy,
		block:     block,
		effRate:   float64(steg.LayerOverhead-4+block) * 8 / n,
	}, nil
}

// groupedPlan is how the grouped method embeds into a w × h plane for a
// requested rate: the payload length to pass to steg.EncodeDeniable and the bits per
// pixel its own stream writes (salt included, any chaff not).
type groupedPlan struct {
	payloadLen int
	block      int
	effRate    float64 // (16 + steg.LayerOverhead - 4 + block) × 8 / N
}

// planGrouped is planTool for the grouped layout: the payload whose padded
// block in a group gives the rate closest to rate, ties to the smaller block.
func planGrouped(w, h int, rate float64) (groupedPlan, error) {
	capacity := steg.DeniableCapacityForDims(w, h, 1, 1)
	if capacity <= 0 {
		return groupedPlan{}, fmt.Errorf("image %dx%d too small for the grouped method", w, h)
	}
	n := float64(w) * float64(h)
	eff := func(block int) float64 { return float64(16+steg.LayerOverhead-4+block) * 8 / n }
	full := capacity + 4
	var cands []groupedPlan
	for b := steg.MinPaddedBlock; b < full; b <<= 1 {
		cands = append(cands, groupedPlan{payloadLen: b - 4 - steg.AuthTagSize, block: b, effRate: eff(b)})
	}
	cands = append(cands, groupedPlan{payloadLen: capacity, block: full, effRate: eff(full)})
	best := cands[0]
	for _, c := range cands[1:] {
		if math.Abs(c.effRate-rate) < math.Abs(best.effRate-rate) {
			best = c
		}
	}
	return best, nil
}

// embedGrouped runs the real steg.EncodeDeniable (grouped layout, 1
// channel × 1 bit), with a random plan.payloadLen-byte payload, as embedTool
// does for steg.Encode.
func embedGrouped(dst, cover []uint8, w, h int, plan groupedPlan, rng *rand.Rand) (changed int, err error) {
	img := planeImage(cover, w, h)
	if err := steg.EncodeDeniable(img, toolPassword, bytes.NewReader(randomBytes(plan.payloadLen, rng)), 1, 1); err != nil {
		return 0, err
	}
	return copyRed(dst, cover, img), nil
}

// planeImage puts a plane into R, G and B of an opaque RGBA image, as
// embedTool does.
func planeImage(cover []uint8, w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i, v := range cover {
		img.Pix[4*i] = v
		img.Pix[4*i+1] = v
		img.Pix[4*i+2] = v
		img.Pix[4*i+3] = 255
	}
	return img
}

// copyRed copies the R plane of img to dst and counts the values that differ
// from cover.
func copyRed(dst, cover []uint8, img *image.RGBA) (changed int) {
	for i := range dst {
		dst[i] = img.Pix[4*i]
		if dst[i] != cover[i] {
			changed++
		}
	}
	return changed
}

func randomBytes(n int, rng *rand.Rand) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(rng.Uint32())
	}
	return b
}

// embedDecoy is the -layers mode's negative class: the real grouped encoder
// (steg.EncodeDeniable or its parallel form, opts.channels × 1 bit) hides a
// random decoyLen-byte payload in one group, chosen at random by the
// encoder, and nothing else. The R plane is copied to dst; the whole image is
// returned for attackers that read the salt or the decoy layer, which span
// every channel the encoder used.
func embedDecoy(dst, cover []uint8, w, h, decoyLen int, opts layerOpts, rng *rand.Rand) (*image.RGBA, int, error) {
	img := planeImage(cover, w, h)
	enc := steg.EncodeDeniable
	if opts.parallel {
		enc = steg.EncodeDeniableParallel
	}
	if err := enc(img, toolPassword, bytes.NewReader(randomBytes(decoyLen, rng)), 1, opts.channels); err != nil {
		return nil, 0, err
	}
	return img, copyRed(dst, cover, img), nil
}

// embedLayers is the -layers mode's positive class: steg.EncodeLayers (or
// EncodeLayersParallel) hides a random decoyLen-byte decoy and a random
// plan.hiddenLen-byte hidden payload, each in its own group. As with the tool
// method, the salt, the group choice and the ±1 directions come from
// crypto/rand inside the encoder. dst and the result are as for embedDecoy.
func embedLayers(dst, cover []uint8, w, h int, plan layersPlan, opts layerOpts, rng *rand.Rand) (*image.RGBA, int, error) {
	img := planeImage(cover, w, h)
	decoy := steg.Layer{Pass: toolPassword, Payload: randomBytes(plan.decoyLen, rng)}
	hidden := steg.Layer{Pass: hiddenPassword, Payload: randomBytes(plan.hiddenLen, rng)}
	enc := steg.EncodeLayers
	if opts.parallel {
		enc = steg.EncodeLayersParallel
	}
	if err := enc(img, decoy, hidden, 1, opts.channels); err != nil {
		return nil, 0, err
	}
	return img, copyRed(dst, cover, img), nil
}
