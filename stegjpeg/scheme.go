package stegjpeg

import (
	"crypto/sha256"
	"encoding/binary"
	"math/rand/v2"
	"sort"

	"github.com/pableeee/steg/cursors"
	"github.com/pableeee/steg/jpegdct"
)

// Scheme constants (format; see docs/adr-004-jpeg-channel.md).
const (
	band      = 4          // slots: luma AC coefficients with 0 < u+v <= band
	nsym      = 112        // Reed-Solomon parity bytes per codeword
	rsN       = 255        // codeword length
	rsK       = rsN - nsym // data bytes per codeword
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

// segments cuts order into segments of seg blocks (dropping the remainder)
// and lists, per segment, its usable coefficients as block*64 + index: blocks
// in order, slots in slot order, skipping wet MCUs.
func segments(blocks []jpegdct.Block, order []uint32, wet []bool, g *wetGrid, seg int) [][]int32 {
	nseg := len(order) / seg
	out := make([][]int32, nseg)
	for s := 0; s < nseg; s++ {
		var lst []int32
		for _, b := range order[s*seg : (s+1)*seg] {
			if wet[g.mcuOf(int(b))] {
				continue
			}
			blk := &blocks[b]
			for _, k := range slots {
				if abs32(blk[k]) >= minAbs {
					lst = append(lst, int32(b)*64+int32(k))
				}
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

// erasedShare is the share of stream bytes with a bit past its segment's
// usable count.
func erasedShare(segs [][]int32, L int) float64 {
	nbytes := streamBytes(len(segs), L)
	if nbytes == 0 {
		return 1
	}
	bad := 0
	for p := 0; p < nbytes; p++ {
		for bit := 0; bit < 8; bit++ {
			b := p*8 + bit
			if b%L >= len(segs[b/L]) {
				bad++
				break
			}
		}
	}
	return float64(bad) / float64(nbytes)
}

// capacityFor is the payload capacity in bytes of nseg segments of L bits.
func capacityFor(nseg, L int) int {
	return streamBytes(nseg, L)/rsN*rsK - Overhead
}

// codewordLayout returns, per codeword, the stream byte positions of its 255
// bytes: a keyed permutation of the stream bytes, cut into codewords.
func codewordLayout(nbytes int, key [32]byte) [][]int {
	perm := blockOrder(nbytes, key)
	ncw := nbytes / rsN
	cw := make([][]int, ncw)
	for c := range cw {
		cw[c] = make([]int, rsN)
		for i := range cw[c] {
			cw[c][i] = int(perm[c*rsN+i])
		}
	}
	return cw
}

// plan is a chosen (segment size, bits per segment) with its segments.
type plan struct {
	seg, L   int
	segs     [][]int32
	capacity int
}

// choosePlan picks among the configurations whose segment shortfall erases
// at most maxErased of the stream. With need >= 0 (frame bytes to fit): the
// smallest L whose capacity holds it, ties to the larger capacity (a
// wet-mask disagreement costs up to L bits). Otherwise, or if none fits, the
// largest capacity. ok is false when no configuration qualifies.
func choosePlan(blocks []jpegdct.Block, wet []bool, g *wetGrid, blocksKey [32]byte, need int) (plan, bool) {
	order := blockOrder(len(blocks), blocksKey)
	var cands []plan
	for _, seg := range segSizes {
		full := segments(blocks, order, wet, g, seg)
		for _, L := range bitBudgets {
			segs := truncate(full, L)
			c := capacityFor(len(segs), L)
			if c > 0 && erasedShare(segs, L) <= maxErased {
				cands = append(cands, plan{seg: seg, L: L, segs: segs, capacity: c})
			}
		}
	}
	if len(cands) == 0 {
		return plan{}, false
	}
	best := -1
	if need >= 0 {
		for i, c := range cands {
			if c.capacity < need {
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

// embedFrame writes the RS-coded frame (ncw*rsK bytes) into a copy of y0
// along plan p and codeword layout cw. In MCUs marked trouble the direction
// is redrawn: always -1 (towards smaller |c|) on attempt 1, random after.
func embedFrame(y0 []jpegdct.Block, p plan, cw [][]int, frame []byte, g *wetGrid,
	dirs *directions, trouble []bool, attempt int) ([]jpegdct.Block, embedStats) {
	y := append([]jpegdct.Block(nil), y0...)
	rs := newRS(nsym)
	var st embedStats
	ncw := len(frame) / rsK
	for c := 0; c < ncw; c++ {
		code := rs.encode(frame[c*rsK : (c+1)*rsK])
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

// readCodeword reads codeword c along plan p from luma blocks y, returning
// the word and its erased byte positions.
func readCodeword(y []jpegdct.Block, p plan, pos []int) ([]byte, []int) {
	word := make([]byte, rsN)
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
