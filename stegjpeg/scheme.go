package stegjpeg

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"math/rand/v2"
	"slices"
	"sort"

	"github.com/pableeee/steg/cursors"
	"github.com/pableeee/steg/jpegdct"
)

// Scheme constants (format; see docs/adr-004-jpeg-channel.md).
const (
	band      = 4          // slots: luma AC coefficients with 0 < u+v <= band
	nsym      = 112        // Reed-Solomon parity bytes per full codeword
	rsN       = 255        // full codeword length
	rsK       = rsN - nsym // data bytes per full codeword
	minAbs    = 2          // a coefficient is usable when |c| >= minAbs
	maxErased = 0.06       // share of stream bytes a segment shortfall may erase
)

// segSizes are the blocks per segment and bitBudgets the bits per segment
// (L) that the sender may pick and the receiver tries.
var (
	segSizes   = []int{16, 32, 64}
	bitBudgets = []int{96, 88, 80, 72, 64, 56, 48, 40, 32, 24, 16, 8}
)

// slots are the natural-order indices of the slots, by u+v then u.
var slots = func() []int {
	var s []int
	for u := 0; u < 8; u++ {
		for v := 0; v < 8; v++ {
			if u+v > 0 && u+v <= band {
				s = append(s, 8*u+v)
			}
		}
	}
	sort.SliceStable(s, func(i, j int) bool {
		ui, vi, uj, vj := s[i]/8, s[i]%8, s[j]/8, s[j]%8
		if ui+vi != uj+vj {
			return ui+vi < uj+vj
		}
		return ui < uj
	})
	return s
}()

func abs32(x int32) int32 {
	if x < 0 {
		return -x
	}
	return x
}

// blockOrder is the keyed permutation of the luma block indices.
func blockOrder(nblocks int, key [32]byte) []uint32 {
	id := make([]uint32, nblocks)
	for i := range id {
		id[i] = uint32(i)
	}
	return cursors.ShuffleGroup(id, key)
}

// layout is the keyed, value-independent order of the slots: the block
// permutation that groups blocks into segments, and a priority per potential
// slot (block, slot) that orders the slots within their block. Both depend
// only on the key and the position, never on coefficient values.
type layout struct {
	order []uint32 // block permutation
	prio  []uint64 // prio[b*len(slots)+j]: priority of slot j of block b
}

// newLayout derives the layout of nblocks luma blocks: the block order from
// blocksKey, the slot priorities from ChaCha8(slotsKey), one Uint64 per
// (block, slot) in block-major, slot order.
func newLayout(nblocks int, blocksKey, slotsKey [32]byte) *layout {
	c := rand.NewChaCha8(slotsKey)
	prio := make([]uint64, nblocks*len(slots))
	for i := range prio {
		prio[i] = c.Uint64()
	}
	return &layout{order: blockOrder(nblocks, blocksKey), prio: prio}
}

// segments cuts the block order into segments of seg blocks (dropping the
// remainder) and lists, per segment, its usable coefficients as
// block*64 + index, skipping wet MCUs: blocks in segment order, and within a
// block its usable slots by priority (ties, which need two equal 64-bit
// draws, by slot). The sender takes the first L, so the changes spread over
// all the band's frequencies instead of piling onto the lowest ones.
//
// The priority orders slots within a block and not across the segment's
// blocks on purpose: a coefficient that becomes usable or unusable then
// shifts only the ones after it, and an MCU whose wet flag flips in the
// channel shifts only the blocks after it in the segment. Ordering the
// whole segment by slot priority puts nearly every block in reach of the
// first L, so a wet flip anywhere in the segment desyncs it; on the replay
// of recorded channel changes that doubled the Reed-Solomon budget on the
// carriers with most wet flips (ADR-004).
func segments(blocks []jpegdct.Block, lay *layout, wet []bool, g *wetGrid, seg int) [][]int32 {
	type cand struct {
		prio uint64
		ref  int32
	}
	nseg := len(lay.order) / seg
	out := make([][]int32, nseg)
	var cs []cand
	for s := 0; s < nseg; s++ {
		var lst []int32
		for _, b := range lay.order[s*seg : (s+1)*seg] {
			if wet[g.mcuOf(int(b))] {
				continue
			}
			blk := &blocks[b]
			cs = cs[:0]
			for j, k := range slots {
				if abs32(blk[k]) >= minAbs {
					cs = append(cs, cand{lay.prio[int(b)*len(slots)+j], int32(b)*64 + int32(k)})
				}
			}
			slices.SortFunc(cs, func(a, b cand) int {
				if a.prio != b.prio {
					return cmp.Compare(a.prio, b.prio)
				}
				return cmp.Compare(a.ref, b.ref)
			})
			for _, c := range cs {
				lst = append(lst, c.ref)
			}
		}
		out[s] = lst
	}
	return out
}

// truncate caps every segment at L coefficients.
func truncate(full [][]int32, L int) [][]int32 {
	out := make([][]int32, len(full))
	for i, s := range full {
		out[i] = s[:min(len(s), L)]
	}
	return out
}

// streamBytes is the number of stream bytes of nseg segments of L bits.
func streamBytes(nseg, L int) int { return nseg * L / 8 }

// erasedBytes marks the stream bytes with a bit past its segment's usable
// count (the bytes erasedShare counts).
func erasedBytes(segs [][]int32, L int) []bool {
	out := make([]bool, streamBytes(len(segs), L))
	for p := range out {
		for bit := 0; bit < 8; bit++ {
			b := p*8 + bit
			if b%L >= len(segs[b/L]) {
				out[p] = true
				break
			}
		}
	}
	return out
}

// erasedShare is the share of stream bytes with a bit past its segment's
// usable count.
func erasedShare(segs [][]int32, L int) float64 {
	er := erasedBytes(segs, L)
	if len(er) == 0 {
		return 1
	}
	bad := 0
	for _, e := range er {
		if e {
			bad++
		}
	}
	return float64(bad) / float64(len(er))
}

// cwShape is a Reed-Solomon codeword size: k data bytes and p parity bytes.
// A codeword shorter than 255 is a shortened code: its 255-k-p leading
// zeros are known to both sides and never written.
type cwShape struct{ k, p int }

func (s cwShape) n() int { return s.k + s.p }

var fullShape = cwShape{rsK, nsym}

// Short codewords. A frame of at most shortK[len-1] bytes is written as one
// shortened codeword: the smallest bucket that holds it, padded with random
// bytes. Longer frames use full (255, 143) codewords. The parity is
// proportional to the data (ratio 112/143, as in the full code), with a
// floor; see ADR-004 for the replay data behind the floor.
var (
	shortK      = []int{40, 64, 96, 120}
	parityFloor = 40
	shortShapes = makeShortShapes(shortK, parityFloor)
)

// parityFor is the parity of a short codeword of k data bytes:
// max(floor, ceil(k * 112/143)).
func parityFor(k, floor int) int {
	return max(floor, (k*nsym+rsK-1)/rsK)
}

func makeShortShapes(ks []int, floor int) []cwShape {
	out := make([]cwShape, len(ks))
	for i, k := range ks {
		out[i] = cwShape{k, parityFor(k, floor)}
	}
	return out
}

// frameShape returns the codeword shape and count for a frame of frameLen
// bytes (payload + Overhead): one short codeword of the smallest bucket that
// holds it, else whole full codewords.
func frameShape(frameLen int) (cwShape, int) {
	for _, s := range shortShapes {
		if frameLen <= s.k {
			return s, 1
		}
	}
	return fullShape, (frameLen + rsK - 1) / rsK
}

// capacityFor is the payload capacity in bytes of nseg segments of L bits:
// whole full codewords if the stream holds one, else the largest short
// codeword that fits. It is <= 0 when not even the smallest fits.
func capacityFor(nseg, L int) int {
	nbytes := streamBytes(nseg, L)
	if nbytes >= rsN {
		return nbytes/rsN*rsK - Overhead
	}
	c := -Overhead
	for _, s := range shortShapes {
		if s.n() <= nbytes {
			c = s.k - Overhead
		}
	}
	return c
}

// streamPerm is the keyed permutation of the stream bytes; codewords take
// consecutive runs of it (cutCodewords).
func streamPerm(nbytes int, key [32]byte) []uint32 {
	return blockOrder(nbytes, key)
}

// cutCodewords cuts perm into as many codewords of n bytes as fit and
// returns, per codeword, its stream byte positions.
func cutCodewords(perm []uint32, n int) [][]int {
	cw := make([][]int, len(perm)/n)
	for c := range cw {
		cw[c] = make([]int, n)
		for i := range cw[c] {
			cw[c][i] = int(perm[c*n+i])
		}
	}
	return cw
}

// codewordLayout returns, per codeword of n bytes, its stream byte
// positions: a keyed permutation of the stream bytes, cut into codewords.
func codewordLayout(nbytes int, key [32]byte, n int) [][]int {
	return cutCodewords(streamPerm(nbytes, key), n)
}

// plan is a chosen (segment size, bits per segment) with its segments.
type plan struct {
	seg, L   int
	segs     [][]int32
	capacity int // payload bytes
	nbytes   int // stream bytes
}

// choosePlan picks among the configurations whose segment shortfall erases
// at most maxErased of the stream. With need >= 0 (stream bytes the frame's
// codewords take): the smallest L whose stream holds them, ties to the larger capacity (a
// wet-mask disagreement costs up to L bits). Otherwise, or if none fits, the
// largest capacity. ok is false when no configuration qualifies.
//
// With fit set (the encoder, which knows its frame), a configuration that
// fails the stream-wide rule still qualifies if its stream holds the frame
// and no codeword actually written gets more than maxCodewordErased of its
// parity in erasures: erased bytes outside the written codewords cost
// nothing. This fallback only runs when the stream-wide rule finds no plan,
// so carriers that qualified before keep the same plan. It is sender-only:
// the receiver derives the erasures from the segments either way.
func choosePlan(blocks []jpegdct.Block, wet []bool, g *wetGrid, lay *layout, need int, fit *frameFit) (plan, bool) {
	var cands, fallback []plan
	var fallbackErased []int
	for _, seg := range segSizes {
		full := segments(blocks, lay, wet, g, seg)
		for _, L := range bitBudgets {
			segs := truncate(full, L)
			c := capacityFor(len(segs), L)
			if c <= 0 {
				continue
			}
			p := plan{seg: seg, L: L, segs: segs, capacity: c, nbytes: streamBytes(len(segs), L)}
			if erasedShare(segs, L) <= maxErased {
				cands = append(cands, p)
			} else if fit != nil && p.nbytes >= need {
				if e := fit.worstErased(segs, L, p.nbytes); e <= fit.limit(maxCodewordErased) {
					fallback = append(fallback, p)
					fallbackErased = append(fallbackErased, e)
				}
			}
		}
	}
	if len(cands) == 0 {
		if len(fallback) == 0 {
			return plan{}, false
		}
		// Fewest erasures in the written codewords, then the smallest L.
		best := 0
		for i, c := range fallback {
			if fallbackErased[i] < fallbackErased[best] ||
				(fallbackErased[i] == fallbackErased[best] && c.L < fallback[best].L) {
				best = i
			}
		}
		return fallback[best], true
	}
	best := -1
	if need >= 0 {
		for i, c := range cands {
			if c.nbytes < need {
				continue
			}
			if best < 0 || c.L < cands[best].L || (c.L == cands[best].L && c.capacity > cands[best].capacity) {
				best = i
			}
		}
	}
	if best < 0 {
		best = 0
		for i, c := range cands {
			if c.capacity > cands[best].capacity {
				best = i
			}
		}
	}
	return cands[best], true
}

// maxCodewordErased is the share of a written codeword's parity that segment
// shortfall may erase under choosePlan's fallback rule; the rest is left for
// the channel (real sends used up to about half of it, ADR-004).
const maxCodewordErased = 0.25

// frameFit is what the encoder knows of its frame: the codeword shape, how
// many codewords it writes and the key of the stream byte permutation.
type frameFit struct {
	shape    cwShape
	ncw      int
	bytesKey [32]byte
}

// limit is share of the codeword parity, in bytes.
func (f *frameFit) limit(share float64) int { return int(share * float64(f.shape.p)) }

// worstErased is the largest number of erased bytes in any codeword the
// frame writes into a stream of nbytes bytes.
func (f *frameFit) worstErased(segs [][]int32, L, nbytes int) int {
	er := erasedBytes(segs, L)
	worst := 0
	for _, cw := range codewordLayout(nbytes, f.bytesKey, f.shape.n())[:f.ncw] {
		e := 0
		for _, b := range cw {
			if er[b] {
				e++
			}
		}
		worst = max(worst, e)
	}
	return worst
}

// subKey derives a 32-byte key for one use from the layout key.
func subKey(layoutKey []byte, what string) [32]byte {
	return sha256.Sum256(append(append([]byte(nil), layoutKey...), []byte("/"+what)...))
}

// embedStats reports one embedding pass.
type embedStats struct {
	changed, lost int
}

// directions draws the ±1 change directions: one value per changed
// coefficient, always drawn in stream order so that redoing some MCUs leaves
// the other MCUs' choices unchanged.
type directions struct {
	main, retry *rand.ChaCha8
}

func newDirections(seed [32]byte, attempt int) *directions {
	rs := seed
	binary.LittleEndian.PutUint64(rs[24:], binary.LittleEndian.Uint64(rs[24:])^uint64(attempt+1)*0x9e3779b97f4a7c15)
	rs = sha256.Sum256(rs[:])
	return &directions{main: rand.NewChaCha8(seed), retry: rand.NewChaCha8(rs)}
}

// embedFrame writes the RS-coded frame (whole codewords of shape sh) into a
// copy of y0 along plan p and codeword layout cw. In MCUs marked trouble the direction
// is redrawn: always -1 (towards smaller |c|) on attempt 1, random after.
func embedFrame(y0 []jpegdct.Block, p plan, sh cwShape, cw [][]int, frame []byte, g *wetGrid,
	dirs *directions, trouble []bool, attempt int) ([]jpegdct.Block, embedStats) {
	y := append([]jpegdct.Block(nil), y0...)
	rs := newRS(sh.p)
	var st embedStats
	ncw := len(frame) / sh.k
	for c := 0; c < ncw; c++ {
		code := rs.encode(frame[c*sh.k : (c+1)*sh.k])
		for i, pos := range cw[c] {
			for bit := 0; bit < 8; bit++ {
				b := pos*8 + bit
				s, o := b/p.L, b%p.L
				if o >= len(p.segs[s]) {
					st.lost++
					continue
				}
				want := int32(code[i]>>bit) & 1
				ref := p.segs[s][o]
				blk, k := ref/64, ref%64
				x := y[blk][k]
				m := abs32(x)
				if m&1 == want {
					continue
				}
				d := int32(1)
				if dirs.main.Uint64()&1 == 0 {
					d = -1
				}
				if trouble[g.mcuOf(int(blk))] {
					if attempt == 1 {
						d = -1
					} else if dirs.retry.Uint64()&1 == 0 {
						d = -1
					} else {
						d = 1
					}
				}
				switch {
				case m == minAbs:
					m++ // never below minAbs: the coefficient must stay usable
				case m >= 1023:
					m--
				default:
					m += d
				}
				if x < 0 {
					m = -m
				}
				y[blk][k] = m
				st.changed++
			}
		}
	}
	return y, st
}

// readCodeword reads the codeword at stream byte positions pos along plan p
// from luma blocks y, returning the word and its erased byte positions.
func readCodeword(y []jpegdct.Block, p plan, pos []int) ([]byte, []int) {
	word := make([]byte, len(pos))
	var era []int
	for i, q := range pos {
		for bit := 0; bit < 8; bit++ {
			b := q*8 + bit
			s, o := b/p.L, b%p.L
			if o >= len(p.segs[s]) {
				era = append(era, i)
				break
			}
			ref := p.segs[s][o]
			word[i] |= byte(abs32(y[ref/64][ref%64])&1) << bit
		}
	}
	return word, era
}
