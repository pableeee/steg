package cursors

import (
	"crypto/sha256"
	"fmt"
	"math"
	"math/rand/v2"
)

// Everything in this file defines the on-image format: changing any of it
// changes which pixel each stream bit lands on and breaks every existing image.
// TestPixelOrderGolden pins the output.

// publicOrderKey keys the ChaCha8 stream for the public prefix of the order.
// It is a fixed, published constant (not a secret): the prefix holds the salt,
// which a decoder must locate before it can derive any key.
var publicOrderKey = sha256.Sum256([]byte("github.com/pableeee/steg/v2 salt positions"))

// MaxPixels is the largest number of pixels a carrier may have: the order
// stores each pixel as a uint32 index (4 bytes per pixel rather than the 16 of
// an image.Point), so indices must stay below 2^32 (and fit an int on 32-bit
// platforms).
const MaxPixels = min(math.MaxUint32, math.MaxInt)

// PixelCount returns width×height, or an error if either dimension is not
// positive or the product exceeds MaxPixels. It never overflows.
func PixelCount(width, height int) (int, error) {
	if width <= 0 || height <= 0 {
		return 0, fmt.Errorf("cursors: invalid image dimensions %dx%d", width, height)
	}
	if int64(width) > MaxPixels/int64(height) {
		return 0, fmt.Errorf("cursors: image %dx%d has more than %d pixels", width, height, int64(MaxPixels))
	}
	return width * height, nil
}

// NewPixelOrder returns the pixel indices of a width×height image in row-major
// order with the first publicLen steps of a Fisher-Yates shuffle applied, driven
// by a ChaCha8 stream under the public key. order[:publicLen] therefore depend
// only on the dimensions and publicLen; order[publicLen:] are not yet shuffled
// and must be finished with FinishPixelOrder before use.
//
// Index i is the pixel at (i % width, i / width) relative to Bounds().Min.
func NewPixelOrder(width, height, publicLen int) ([]uint32, error) {
	n, err := PixelCount(width, height)
	if err != nil {
		return nil, err
	}
	if publicLen < 0 || publicLen > n {
		return nil, fmt.Errorf("cursors: image has %d pixels, need at least %d", n, publicLen)
	}
	order := make([]uint32, n)
	for i := range order {
		order[i] = uint32(i)
	}
	shuffleRange(order, 0, publicLen, publicOrderKey)
	return order, nil
}

// FinishPixelOrder continues the Fisher-Yates shuffle started by NewPixelOrder
// over order[publicLen:], driven by a ChaCha8 stream keyed with orderKey. The
// result is a permutation of all pixels whose public prefix is unchanged.
func FinishPixelOrder(order []uint32, publicLen int, orderKey [32]byte) {
	shuffleRange(order, publicLen, len(order), orderKey)
}

// shuffleRange performs Fisher-Yates steps from..to-1 over the whole slice:
// step i swaps order[i] with order[i+uniform(n-i)]. The last step (i = n-1)
// is always the identity and is skipped, so it consumes no stream output.
func shuffleRange(order []uint32, from, to int, key [32]byte) {
	NewShuffler(order, from, key).Extend(to)
}

// Shuffler runs the Fisher-Yates steps of shuffleRange lazily, consuming the
// ChaCha8 stream in the same order, so the result of any sequence of Extend
// calls is the result of one shuffleRange over the same steps.
//
// Step i only touches order[i] and a later element, so once steps up to t-1
// have run, order[:t] is final: it equals the first t elements of the
// complete shuffle. A stream that writes or reads only the first t pixels of
// its order therefore needs only t steps, not len(order). That is what makes
// the encoder's cost follow the payload instead of the carrier, and what lets
// the decoder reject a wrong layout after shuffling only the pixels of the
// container's length field.
type Shuffler struct {
	order []uint32
	src   *rand.ChaCha8
	next  int // next step to run
}

// NewShuffler returns a Shuffler whose first step is from, keyed with key.
// order is shuffled in place by Extend.
func NewShuffler(order []uint32, from int, key [32]byte) *Shuffler {
	return &Shuffler{order: order, src: rand.NewChaCha8(key), next: from}
}

// Extend runs the steps up to to-1 that have not run yet, so that
// order[:to] is final. Values past the last step are clamped; a to at or
// below the steps already run does nothing.
func (s *Shuffler) Extend(to int) {
	n := len(s.order)
	if to > n-1 {
		to = n - 1
	}
	order := s.order
	for i := s.next; i < to; i++ {
		j := i + int(uniform(s.src, uint64(n-i)))
		order[i], order[j] = order[j], order[i]
	}
	if to > s.next {
		s.next = to
	}
}

// uniform returns an unbiased value in [0, n) for n > 0 from src's raw 64-bit
// output, by rejection sampling: draws below (2^64 - n) mod n are discarded so
// the accepted range is an exact multiple of n. Format-defining: this is used
// instead of rand.Rand.IntN/Shuffle, whose algorithms carry no stability
// guarantee, while ChaCha8.Uint64 is fixed by the chacha8rand spec.
//
// The threshold is below n, so a draw x >= n is always accepted, and the
// threshold (a second 64-bit division) is only computed for the rare draw
// below n (probability n/2^64). The accepted values, and so the order, are
// exactly those of computing the threshold first.
func uniform(src *rand.ChaCha8, n uint64) uint64 {
	for {
		x := src.Uint64()
		if x >= n || x >= -n%n {
			return x % n
		}
	}
}

// groupDomain separates the key of the public group partition from every other
// use of SHA-256 in the format. Format-defining, like publicOrderKey.
const groupDomain = "github.com/pableeee/steg/v3 pixel groups"

// PixelGroups splits the pixels after the public prefix into the two disjoint
// groups of the grouped layout. order is an order from NewPixelOrder with the
// same publicLen, not yet finished; it is not modified. The remainder
// order[publicLen:] is shuffled with Fisher-Yates under a ChaCha8 stream keyed
// by SHA-256(groupDomain || salt), and cut in the middle: g0 is the first
// floor(r/2) pixels, g1 the other ceil(r/2), for r = len(order) - publicLen.
//
// The partition is public: anyone who reads the salt can compute it. It
// depends on the salt so that it differs per image. Each group is then
// ordered secretly by ShuffleGroup.
func PixelGroups(order []uint32, publicLen int, salt []byte) (g0, g1 []uint32) {
	h := sha256.New()
	h.Write([]byte(groupDomain))
	h.Write(salt)
	var key [32]byte
	copy(key[:], h.Sum(nil))

	rest := append([]uint32(nil), order...)
	shuffleRange(rest, publicLen, len(rest), key)
	rest = rest[publicLen:]
	half := len(rest) / 2
	return rest[:half:half], rest[half:]
}

// ShuffleGroup returns a copy of group in the order of a full Fisher-Yates
// shuffle driven by a ChaCha8 stream keyed with orderKey: the secret traversal
// order of one layer within its group. group is not modified.
func ShuffleGroup(group []uint32, orderKey [32]byte) []uint32 {
	g := append([]uint32(nil), group...)
	shuffleRange(g, 0, len(g), orderKey)
	return g
}

// Partition is PixelGroups done lazily and in place, for the encoder and the
// decoder, which need group 0 more often than group 1 and never need the
// copies PixelGroups makes.
//
// Group 0 is order[publicLen:publicLen+half] and is final once the partition
// shuffle has run its first half steps (Group0 runs them); group 1 is the
// rest and needs every step (Group1). The prefix order[:publicLen] is never
// touched. The groups are slices of order, so a caller may shuffle a group in
// place: the partition steps that remain after Group0 only touch group 1.
type Partition struct {
	sh             *Shuffler
	order          []uint32
	publicLen, mid int
}

// NewPartition prepares the public partition of order (from NewPixelOrder with
// publicLen, not yet finished) under salt, without running any step.
func NewPartition(order []uint32, publicLen int, salt []byte) *Partition {
	h := sha256.New()
	h.Write([]byte(groupDomain))
	h.Write(salt)
	var key [32]byte
	copy(key[:], h.Sum(nil))
	half := (len(order) - publicLen) / 2
	return &Partition{
		sh:        NewShuffler(order, publicLen, key),
		order:     order,
		publicLen: publicLen,
		mid:       publicLen + half,
	}
}

// Group0 runs the partition steps group 0 needs and returns it, as a slice
// of order with its capacity clipped. Equal to PixelGroups' g0.
func (p *Partition) Group0() []uint32 {
	p.sh.Extend(p.mid)
	return p.order[p.publicLen:p.mid:p.mid]
}

// Group1 runs every remaining partition step and returns group 1 as a slice
// of order. Equal to PixelGroups' g1, also when group 0 has already been
// shuffled in place: the steps that remain after Group0 only touch group 1.
func (p *Partition) Group1() []uint32 {
	p.sh.Extend(len(p.order))
	return p.order[p.mid:]
}
