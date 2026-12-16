// Package stegjpeg hides an encrypted payload in the quantized luma DCT
// coefficients of a JPEG so that it survives recompression by a messaging
// channel; it targets WhatsApp on iPhone (resize to <= 1280 px, IJG quality
// 75, 4:2:0). It is the Go port of the prototype in steg-channel-test
// (proto/wa.py). Format and threat model: docs/adr-004-jpeg-channel.md.
//
// Experimental: the format may change, a trained detector finds it (see
// "Detectability" in the ADR), and there are no deniable layers or sender
// authentication.
package stegjpeg

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/pableeee/steg/jpegdct"
	"golang.org/x/crypto/argon2"
)

// Overhead is the frame overhead in bytes: 4 (masked length) + 16 (per-image
// salt) + 16 (AES-GCM tag).
const Overhead = 4 + saltSize + 16

const saltSize = 16

// maxAttempts bounds the sender's wet-mask settling loop; after
// retryAttempts the MCUs that still clip are left clipping ("junk").
const (
	maxAttempts   = 40
	retryAttempts = 6
)

// lockedErased is the share of stream bytes that junk MCUs may erase before
// the sender gives up its chosen configuration.
const lockedErased = 2 * maxErased

// lockedCodewordErased is the same limit per written codeword, as a share of
// its parity (the counterpart of maxCodewordErased).
const lockedCodewordErased = 0.35

// domain strings: changing any of them is a format break.
const (
	argonSaltDomain = "github.com/pableeee/steg jpeg-channel v3 argon2id"
	hkdfInfo        = "github.com/pableeee/steg jpeg-channel v3 aead"
	capacityKeyStr  = "github.com/pableeee/steg jpeg-channel v3 capacity estimate"
)

var (
	// ErrNothingFound is returned by Decode when no configuration yields a
	// payload that authenticates: wrong password, no payload, or too much
	// damage.
	ErrNothingFound = errors.New("stegjpeg: no payload found (wrong password, no payload, or too damaged)")
	// ErrTooSmooth means no configuration qualifies on the carrier under
	// this password's block order: too few usable coefficients outside the
	// wet MCUs. On photos with large dark, bright or saturated areas it
	// depends on the password, so another password may work.
	ErrTooSmooth = errors.New("stegjpeg: carrier has too few usable coefficients " +
		"(on photos with large dark, bright or saturated areas this depends on the password; try another password or photo)")
	// ErrClipping means the changes kept pushing too many 16x16 blocks to
	// black or white: the blocks left clipping (which the receiver skips)
	// would erase too much of the stream. It happens on carriers whose
	// textured areas sit next to near-black or near-white ones. A short
	// payload writes one short codeword (about 300 changes for 1 byte), so
	// it is rare for short payloads but still possible.
	ErrClipping = errors.New("stegjpeg: the changes make too many blocks clip to black or white; " +
		"use a smaller payload or another photo (less near-black or near-white area)")
)

// PayloadTooLargeError reports a payload over the carrier's capacity.
type PayloadTooLargeError struct{ Size, Capacity int }

func (e *PayloadTooLargeError) Error() string {
	return fmt.Sprintf("stegjpeg: payload of %d bytes exceeds the carrier's capacity of %d bytes", e.Size, e.Capacity)
}

// keys are the password-derived keys.
type keys struct {
	blocks, bytes [32]byte // block and stream-byte permutations
	slots         [32]byte // slot priorities within a segment
	aead          []byte   // HKDF input for the per-image AEAD key
	lenMask       uint32
}

// deriveKeys runs Argon2id (the parameters of steg/steg.go) on pass with a
// fixed salt: the layout must be computable from the password alone, since a
// public per-image salt would need a public, checkable error-correcting
// code to survive the channel (ADR-004). The per-image random salt inside the
// frame makes the AEAD key unique per image.
func deriveKeys(pass []byte) keys {
	s := sha256.Sum256([]byte(argonSaltDomain))
	out := argon2.IDKey(pass, s[:16], 2, 64*1024, 4, 68)
	return keys{
		blocks:  subKey(out[:32], "blocks"),
		bytes:   subKey(out[:32], "bytes"),
		slots:   subKey(out[:32], "slots"),
		aead:    out[32:64],
		lenMask: binary.LittleEndian.Uint32(out[64:68]),
	}
}

// layout is the slot layout of nblocks luma blocks under k.
func (k keys) layout(nblocks int) *layout { return newLayout(nblocks, k.blocks, k.slots) }

func (k keys) gcm(salt []byte) (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, k.aead, salt, hkdfInfo, 32)
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// checkCarrier accepts 1-component images and 3-component images whose
// first component has the largest sampling factors.
func checkCarrier(m *jpegdct.Image) error {
	if err := m.Validate(); err != nil {
		return err
	}
	y := &m.Components[0]
	for _, c := range m.Components[1:] {
		if c.H > y.H || c.V > y.V || y.H%c.H != 0 || y.V%c.V != 0 {
			return fmt.Errorf("stegjpeg: unsupported sampling: luma %dx%d, chroma %dx%d", y.H, y.V, c.H, c.V)
		}
	}
	return nil
}

// Capacity estimates the payload capacity in bytes of a prepared carrier.
// The exact value depends on the password's block permutation; Encode
// reports the exact one when a payload does not fit.
//
// The estimate is the median over capacityTrials public keys (no Argon2id),
// because near the limits the result depends on the block order. For each
// key the planned capacity is checked with a trial encode: if a full frame
// makes too many blocks clip (ErrClipping), the largest whole number of
// codewords that settles counts, 0 if not even one does.
func Capacity(carrier *jpegdct.Image) (int, error) {
	if err := checkCarrier(carrier); err != nil {
		return 0, err
	}
	caps := make([]int, capacityTrials)
	for i := range caps {
		var tk keys
		tk.blocks = subKey([]byte(capacityKeyStr), fmt.Sprintf("trial %d blocks", i))
		tk.bytes = subKey([]byte(capacityKeyStr), fmt.Sprintf("trial %d bytes", i))
		tk.slots = subKey([]byte(capacityKeyStr), fmt.Sprintf("trial %d slots", i))
		c, err := trialCapacity(carrier, tk)
		if err != nil {
			return 0, err
		}
		caps[i] = c
	}
	slices.Sort(caps)
	return caps[len(caps)/2], nil
}

// capacityTrials is the number of public keys Capacity tries (odd, for the
// median).
const capacityTrials = 5

// trialCapacity is Capacity under one key.
func trialCapacity(carrier *jpegdct.Image, tk keys) (int, error) {
	g := newWetGrid(carrier)
	y := carrier.Components[0].Blocks
	p, ok := choosePlan(y, g.compute(y), g, tk.layout(len(y)), -1, nil)
	if !ok || p.capacity <= 0 {
		// No plan passes the stream-wide rule, but the encoder's fallback
		// (choosePlan with a frameFit) may still place a short codeword:
		// let the trial encodes of the short buckets decide.
		p = plan{capacity: shortShapes[len(shortShapes)-1].k - Overhead}
	}
	settles := func(frameLen int) (bool, error) {
		frame := make([]byte, frameLen)
		var seed [32]byte
		if _, err := rand.Read(frame); err != nil {
			return false, err
		}
		if _, err := rand.Read(seed[:]); err != nil {
			return false, err
		}
		_, _, err := embed(carrier, tk, frame, len(frame)-Overhead, seed)
		var tooLarge *PayloadTooLargeError
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, ErrClipping), errors.Is(err, ErrTooSmooth), errors.As(err, &tooLarge):
			return false, nil
		}
		return false, err
	}
	top := (p.capacity + Overhead) / rsK // full codewords, 0 for a short plan
	if top > 0 {
		if ok, err := settles(top * rsK); err != nil || ok {
			return p.capacity, err
		}
		// Largest codeword count in [0, top) that settles; settling gets
		// harder with more changes, so the outcome is (nearly) monotonic.
		lo, hi := 0, top
		for hi-lo > 1 {
			mid := (lo + hi) / 2
			ok, err := settles(mid * rsK)
			if err != nil {
				return 0, err
			}
			if ok {
				lo = mid
			} else {
				hi = mid
			}
		}
		if lo > 0 {
			return lo*rsK - Overhead, nil
		}
	}
	// Not even one full codeword: the largest short bucket that settles.
	for i := len(shortShapes) - 1; i >= 0; i-- {
		k := shortShapes[i].k
		if k-Overhead > p.capacity {
			continue
		}
		ok, err := settles(k)
		if err != nil {
			return 0, err
		}
		if ok {
			return k - Overhead, nil
		}
	}
	return 0, nil
}

// EncodeInfo describes an encode.
type EncodeInfo struct {
	Seg, L    int // segment size in blocks, bits per segment
	Codewords int
	K, Parity int // data and parity bytes per codeword
	Capacity  int // capacity of the chosen configuration
	Changed   int // coefficients changed
	LostBits  int // stream bits past a segment's usable count
	WetMCUs   int // MCUs skipped (including junk)
	JunkMCUs  int // MCUs left clipping on purpose
	MCUs      int
	Attempts  int
}

// Encode hides payload in a prepared carrier (see Prepare) under pass and
// returns the stego image; the carrier is not modified. It fails before
// changing anything if the payload does not fit.
func Encode(carrier *jpegdct.Image, payload, pass []byte) (*jpegdct.Image, EncodeInfo, error) {
	var info EncodeInfo
	if err := checkCarrier(carrier); err != nil {
		return nil, info, err
	}
	k := deriveKeys(pass)
	frame, err := buildFrame(k, payload)
	if err != nil {
		return nil, info, err
	}
	var seed [32]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return nil, info, err
	}
	return embed(carrier, k, frame, len(payload), seed)
}

// buildFrame returns [len ^ mask][salt][AES-GCM(payload) || tag] with a
// fresh random salt, padded with random bytes to its short bucket or to
// whole full codewords (frameShape).
func buildFrame(k keys, payload []byte) ([]byte, error) {
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	aead, err := k.gcm(salt)
	if err != nil {
		return nil, err
	}
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(payload))^k.lenMask)
	frame := append(append(hdr[:], salt...), aead.Seal(nil, make([]byte, aead.NonceSize()), payload, hdr[:])...)
	sh, ncw := frameShape(len(frame))
	pad := make([]byte, ncw*sh.k-len(frame))
	if _, err := rand.Read(pad); err != nil {
		return nil, err
	}
	return append(frame, pad...), nil
}

// embed writes frame (a short bucket or whole full codewords, as buildFrame
// pads it) into a copy of carrier under k,
// settling the wet mask; payloadLen is the plaintext length, for the
// capacity check. Directions come from seed.
func embed(carrier *jpegdct.Image, k keys, frame []byte, payloadLen int, seed [32]byte) (*jpegdct.Image, EncodeInfo, error) {
	var info EncodeInfo
	sh, ncw := frameShape(len(frame))
	if ncw*sh.k != len(frame) {
		return nil, info, errors.New("stegjpeg: internal error: frame is not a whole number of codewords")
	}
	need := ncw * sh.n() // stream bytes written
	stego := carrier.Clone()
	y0 := carrier.Components[0].Blocks
	g := newWetGrid(carrier)
	wet := g.compute(y0)
	trouble := make([]bool, len(wet))
	junk := map[int][]jpegdct.Block{} // MCU -> its luma blocks, left clipping
	bw, bh := carrier.Components[0].BlocksW, carrier.Components[0].BlocksH
	mcuBlocks := func(i int) []int {
		my, mx := i/g.mw, i%g.mw
		var out []int
		for j := 0; j < 4; j++ {
			by, bx := 2*my+j/2, 2*mx+j%2
			if by < bh && bx < bw {
				out = append(out, by*bw+bx)
			}
		}
		return out
	}

	lay := k.layout(len(y0))
	fit := &frameFit{shape: sh, ncw: ncw, bytesKey: k.bytes}
	var locked plan
	for attempt := 0; ; attempt++ {
		if attempt == maxAttempts {
			return nil, info, ErrClipping
		}
		// The configuration is chosen once, on the carrier's own wet mask.
		// Later attempts keep it while the MCUs left clipping erase at most
		// lockedErased of the stream, or lockedCodewordErased of a written
		// codeword's parity: its codeword count does not depend on
		// the mask, and re-choosing could drop a whole codeword of capacity
		// for a few junk MCUs.
		var p plan
		if attempt > 0 {
			segs := truncate(segments(y0, lay, wet, g, locked.seg), locked.L)
			if erasedShare(segs, locked.L) <= lockedErased ||
				fit.worstErased(segs, locked.L, locked.nbytes) <= fit.limit(lockedCodewordErased) {
				p = locked
				p.segs = segs
			}
		}
		if p.segs == nil {
			var ok bool
			p, ok = choosePlan(y0, wet, g, lay, need, fit)
			if !ok {
				if attempt > 0 {
					// Only the blocks left clipping took the plans away.
					return nil, info, ErrClipping
				}
				return nil, info, ErrTooSmooth
			}
			if p.capacity < payloadLen {
				if attempt > 0 {
					return nil, info, ErrClipping
				}
				return nil, info, &PayloadTooLargeError{Size: payloadLen, Capacity: max(p.capacity, 0)}
			}
			locked = p
		}
		cw := codewordLayout(streamBytes(len(p.segs), p.L), k.bytes, sh.n())
		y, st := embedFrame(y0, p, sh, cw, frame, g, newDirections(seed, attempt), trouble, attempt)
		for mcu, blks := range junk {
			for i, bi := range mcuBlocks(mcu) {
				y[bi] = blks[i]
			}
		}
		now := g.compute(y)
		settled := true
		var fresh []int
		for i := range now {
			if now[i] != wet[i] {
				settled = false
			}
			if now[i] && !wet[i] {
				fresh = append(fresh, i)
			}
		}
		info = EncodeInfo{Seg: p.seg, L: p.L, Codewords: ncw, K: sh.k, Parity: sh.p, Capacity: p.capacity, Changed: st.changed,
			LostBits: st.lost, JunkMCUs: len(junk), MCUs: len(wet), Attempts: attempt + 1}
		if settled {
			info.WetMCUs = countTrue(wet)
			// st.changed counts this pass only; the junk MCUs keep the
			// changes of the attempt that made them clip, so count what
			// really differs from the carrier.
			info.Changed = 0
			for bi := range y {
				for c := range y[bi] {
					if y[bi][c] != y0[bi][c] {
						info.Changed++
					}
				}
			}
			stego.Components[0].Blocks = y
			return stego, info, nil
		}
		if len(fresh) == 0 {
			// A wet MCU turned dry. Wet MCUs are never written and junk
			// MCUs get their clipping blocks back, and the test reads only
			// an MCU's own blocks, so this cannot happen.
			return nil, info, errors.New("stegjpeg: internal error: a wet MCU turned dry")
		}
		for _, i := range fresh {
			if attempt < retryAttempts {
				trouble[i] = true
				continue
			}
			var blks []jpegdct.Block
			for _, bi := range mcuBlocks(i) {
				blks = append(blks, y[bi])
			}
			junk[i] = blks
			wet[i] = true
		}
	}
}

// DecodeInfo describes a successful decode.
type DecodeInfo struct {
	Seg, L    int
	Codewords int
	K, Parity int // data and parity bytes per codeword
	// MaxBudget is the largest Reed-Solomon budget used by a codeword
	// (erasures + 2*errors), out of Parity.
	MaxBudget int
	Erasures  int // total erased bytes
	Errors    int // total corrected byte errors
}

// NSym is the Reed-Solomon parity of a full codeword. Short codewords have
// less; DecodeInfo.Parity is the one a decode used.
const NSym = nsym

// Decode extracts the payload hidden by Encode under pass. It tries every
// (segment size, bits per segment) configuration and, in each, every short
// codeword bucket and then full codewords; only an authenticated payload is
// returned.
func Decode(m *jpegdct.Image, pass []byte) ([]byte, DecodeInfo, error) {
	if err := checkCarrier(m); err != nil {
		return nil, DecodeInfo{}, err
	}
	k := deriveKeys(pass)
	y := m.Components[0].Blocks
	g := newWetGrid(m)
	wet := g.compute(y)
	lay := k.layout(len(y))
	shapes := append(append([]cwShape(nil), shortShapes...), fullShape)
	codes := make([]*rsCode, len(shapes))
	for i, sh := range shapes {
		codes[i] = newRS(sh.p)
	}
	for _, seg := range segSizes {
		full := segments(y, lay, wet, g, seg)
		for _, L := range bitBudgets {
			p := plan{seg: seg, L: L, segs: truncate(full, L)}
			nbytes := streamBytes(len(p.segs), L)
			if nbytes < shapes[0].n() {
				continue
			}
			perm := streamPerm(nbytes, k.bytes)
			for si, sh := range shapes {
				if nbytes < sh.n() {
					break
				}
				if pt, info, ok := tryShape(y, p, perm, sh, codes[si], k); ok {
					return pt, info, nil
				}
			}
		}
	}
	return nil, DecodeInfo{}, ErrNothingFound
}

// tryShape reads a frame of codewords of shape sh along plan p and stream
// permutation perm, and returns the payload if it authenticates.
func tryShape(y []jpegdct.Block, p plan, perm []uint32, sh cwShape, rs *rsCode, k keys) ([]byte, DecodeInfo, bool) {
	cw := cutCodewords(perm, sh.n())
	info := DecodeInfo{Seg: p.seg, L: p.L, K: sh.k, Parity: sh.p}
	readCW := func(c int) ([]byte, bool) {
		word, era := readCodeword(y, p, cw[c])
		if len(era) > sh.p {
			return nil, false
		}
		nerr, err := rs.decode(word, era)
		if err != nil {
			return nil, false
		}
		info.MaxBudget = max(info.MaxBudget, len(era)+2*nerr)
		info.Erasures += len(era)
		info.Errors += nerr
		return word[:sh.k], true
	}
	first, ok := readCW(0)
	if !ok {
		return nil, info, false
	}
	n := int(binary.LittleEndian.Uint32(first[:4]) ^ k.lenMask)
	if n < 0 || n > len(cw)*sh.k {
		return nil, info, false
	}
	// The sender uses the smallest shape that holds the frame; any other
	// length is not this shape's.
	fs, ncw := frameShape(n + Overhead)
	if fs != sh || ncw > len(cw) {
		return nil, info, false
	}
	frame := first
	for c := 1; c < ncw; c++ {
		w, ok := readCW(c)
		if !ok {
			return nil, info, false
		}
		frame = append(frame, w...)
	}
	aead, err := k.gcm(frame[4 : 4+saltSize])
	if err != nil {
		return nil, info, false
	}
	ct := frame[4+saltSize : 4+saltSize+n+16]
	pt, err := aead.Open(nil, make([]byte, aead.NonceSize()), ct, frame[:4])
	if err != nil {
		return nil, info, false
	}
	info.Codewords = ncw
	return pt, info, true
}

func countTrue(b []bool) int {
	n := 0
	for _, x := range b {
		if x {
			n++
		}
	}
	return n
}
