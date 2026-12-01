package cursors

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// The lazy Shuffler must produce exactly the shuffle shuffleRange did before
// it existed, whatever the sequence of Extend calls: the order is part of the
// format. referenceShuffle is the original loop, kept here as the reference.
func referenceShuffle(order []uint32, from, to int, key [32]byte) {
	n := len(order)
	if to > n-1 {
		to = n - 1
	}
	src := rand.NewChaCha8(key)
	for i := from; i < to; i++ {
		j := i + int(uniform(src, uint64(n-i)))
		order[i], order[j] = order[j], order[i]
	}
}

func identity(n int) []uint32 {
	o := make([]uint32, n)
	for i := range o {
		o[i] = uint32(i)
	}
	return o
}

func TestShufflerMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for trial := range 200 {
		n := 1 + rng.IntN(500)
		from := rng.IntN(n)
		key := [32]byte{byte(trial), 7}

		want := identity(n)
		referenceShuffle(want, from, n, key)

		got := identity(n)
		sh := NewShuffler(got, from, key)
		// Random, possibly repeated or decreasing, extension points; after
		// each one the prefix it covers must already be final.
		for range rng.IntN(6) {
			to := rng.IntN(n + 3)
			sh.Extend(to)
			if to <= n && !slices.Equal(got[:to], want[:to]) {
				t.Fatalf("trial %d: prefix %d differs after Extend(%d)", trial, to, to)
			}
		}
		sh.Extend(n)
		if !slices.Equal(got, want) {
			t.Fatalf("trial %d (n=%d, from=%d): final order differs", trial, n, from)
		}
	}
}

// Partition must give PixelGroups' groups, including group 1 after group 0
// was shuffled in place, which is what the encoder and decoder do.
func TestPartitionMatchesPixelGroups(t *testing.T) {
	salt := []byte("0123456789abcdef")
	for _, dims := range [][2]int{{1, 50}, {7, 9}, {64, 64}, {300, 200}} {
		k := min(43, dims[0]*dims[1])
		base, err := NewPixelOrder(dims[0], dims[1], k)
		if err != nil {
			t.Fatal(err)
		}
		w0, w1 := PixelGroups(base, k, salt)

		order := slices.Clone(base)
		p := NewPartition(order, k, salt)
		g0 := p.Group0()
		if !slices.Equal(g0, w0) {
			t.Fatalf("%v: group 0 differs", dims)
		}
		if cap(g0) != len(g0) {
			t.Fatalf("%v: group 0 capacity not clipped", dims)
		}
		want0 := ShuffleGroup(w0, [32]byte{9})
		NewShuffler(g0, 0, [32]byte{9}).Extend(len(g0))
		if !slices.Equal(g0, want0) {
			t.Fatalf("%v: in-place group 0 shuffle differs", dims)
		}
		if g1 := p.Group1(); !slices.Equal(g1, w1) {
			t.Fatalf("%v: group 1 differs after group 0 was shuffled in place", dims)
		}
		if !slices.Equal(order[:k], base[:k]) {
			t.Fatalf("%v: public prefix modified", dims)
		}
	}
}
