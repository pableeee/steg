package steg

import (
	"bytes"
	"fmt"
	"image"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pableeee/steg/cursors"
)

// changesPerGroup counts the pixels of each public group of m that differ
// from orig.
func changesPerGroup(t *testing.T, orig, m *image.RGBA, bpc, ch int) [2]int {
	t.Helper()
	var salt [saltBytes]byte
	order, k, err := prepareSalt(m, bpc, ch, &salt, false)
	require.NoError(t, err)
	g0, g1 := cursors.PixelGroups(order, k, salt[:])
	var n [2]int
	for i, g := range [][]uint32{g0, g1} {
		for _, p := range g {
			if !bytes.Equal(orig.Pix[4*p:4*p+4], m.Pix[4*p:4*p+4]) {
				n[i]++
			}
		}
	}
	return n
}

// expectedChanges is the number of pixels a stream of blockLen-byte padded
// block touches in a group, and the share of them that change: a pixel stays
// only if all its bpp written bits already matched (probability 2^-bpp).
func expectedChanges(blockLen, bpp int) float64 {
	touched := pixelsFor(containerEnd(0, int64(blockLen)), bpp, 1<<30)
	return float64(touched) * (1 - 1/float64(int(1)<<bpp))
}

// requireComparable checks that each group changed about as many pixels as a
// stream of blockLen bytes changes: within 10% of the expectation, far more
// than the binomial spread at these sizes (a few percent at most).
func requireComparable(t *testing.T, n [2]int, blockLen, bpp int, what string) {
	t.Helper()
	want := expectedChanges(blockLen, bpp)
	for g, c := range n {
		require.InDelta(t, want, float64(c), 0.1*want, "%s: group %d changed %d pixels, want about %.0f", what, g, c, want)
	}
}

// A single payload in the grouped layout writes both groups: its own stream
// in one and chaff of the same length in the other, so both change about the
// same number of pixels.
func TestSinglePayloadWritesChaff(t *testing.T) {
	for _, cfg := range []struct{ bpc, ch, size int }{{1, 3, 1000}, {1, 1, 300}, {2, 3, 5000}} {
		for _, parallel := range []bool{false, true} {
			t.Run(fmt.Sprintf("%dch_%dbpc_%dB_parallel=%v", cfg.ch, cfg.bpc, cfg.size, parallel), func(t *testing.T) {
				orig := noisyRGBA(256, 256, int64(cfg.size))
				m := cloneRGBA(orig)
				enc := EncodeDeniable
				if parallel {
					enc = EncodeDeniableParallel
				}
				payload := patternPayload(cfg.size)
				require.NoError(t, enc(m, []byte("pw"), bytes.NewReader(payload), cfg.bpc, cfg.ch))
				got, err := Decode(m, []byte("pw"), cfg.bpc, cfg.ch)
				require.NoError(t, err)
				require.Equal(t, payload, got)

				block := paddedSize(cfg.size, DeniableCapacityBytes(m, cfg.bpc, cfg.ch))
				requireComparable(t, changesPerGroup(t, orig, m, cfg.bpc, cfg.ch), block, cfg.bpc*cfg.ch, "single payload")
			})
		}
	}
}

// With a decoy and a smaller hidden payload, the hidden block is padded to the
// decoy's: both containers have the same length, so both groups change about
// the same number of pixels. Decoding is unaffected by the extra padding.
func TestLayersEqualStreams(t *testing.T) {
	for _, parallel := range []bool{false, true} {
		orig := noisyRGBA(256, 256, 3)
		m := cloneRGBA(orig)
		decoy := Layer{Pass: []byte("decoy"), Payload: patternPayload(3000)}
		hidden := Layer{Pass: []byte("hidden"), Payload: patternPayload(10)}
		enc := EncodeLayers
		if parallel {
			enc = EncodeLayersParallel
		}
		require.NoError(t, enc(m, decoy, hidden, 1, 3))

		var salt [saltBytes]byte
		order, k, err := prepareSalt(m, 1, 3, &salt, false)
		require.NoError(t, err)
		g0, g1 := cursors.PixelGroups(order, k, salt[:])
		maxGroup := int64(DeniableCapacityBytes(m, 1, 3)) + 4
		var blocks []int
		for _, l := range []Layer{decoy, hidden} {
			keys := deriveMainKeys(l.Pass, salt[:])
			found := false
			for _, g := range [][]uint32{g0, g1} {
				if padded, err := readStream(m, keys, groupStream(g, keys), maxGroup, 1, 3); err == nil {
					got, err := extractRealPayload(padded)
					require.NoError(t, err)
					require.Equal(t, l.Payload, got)
					blocks = append(blocks, len(padded))
					found = true
				}
			}
			require.True(t, found)
		}
		decoyBlock := paddedSize(len(decoy.Payload), DeniableCapacityBytes(m, 1, 3))
		require.Equal(t, []int{decoyBlock, decoyBlock}, blocks, "the hidden block was not padded to the decoy's")
		requireComparable(t, changesPerGroup(t, orig, m, 1, 3), decoyBlock, 3, "decoy + hidden")
	}
}

// Chaff never decodes: its keys come from crypto/rand, so no password derives
// them. A chaff stream written on its own into a group reads back only under
// its own keys, and in a single-payload image no other password finds a layer
// in either group.
func TestChaffNeverDecodes(t *testing.T) {
	m := noisyRGBA(128, 128, 5)
	var salt [saltBytes]byte
	order, k, err := prepareSalt(m, 1, 3, &salt, true)
	require.NoError(t, err)
	g0, _ := cursors.PixelGroups(order, k, salt[:])
	ck, block, err := chaff(256)
	require.NoError(t, err)
	s := groupStream(g0, ck)
	require.NoError(t, writeStream(m, ck, s, block, 1, 3))
	maxGroup := int64(DeniableCapacityBytes(m, 1, 3)) + 4
	got, err := readStream(m, ck, s, maxGroup, 1, 3)
	require.NoError(t, err, "chaff does not read back under its own keys")
	require.Equal(t, block, got)
	for i := 0; i < 8; i++ {
		_, err := Decode(m, []byte(fmt.Sprintf("guess-%d", i)), 1, 3)
		require.Error(t, err)
	}

	m = noisyRGBA(128, 128, 6)
	require.NoError(t, EncodeDeniable(m, []byte("pw"), bytes.NewReader(patternPayload(500)), 1, 3))
	g, _ := groupOf(t, m, []byte("pw"), 1, 3)
	require.NotEqual(t, -1, g)
	for i := 0; i < 8; i++ {
		g, _ := groupOf(t, m, []byte(fmt.Sprintf("guess-%d", i)), 1, 3)
		require.Equal(t, -1, g, "a wrong password decoded a group")
	}

	// Two chaff draws never share keys.
	a, _, err := chaff(64)
	require.NoError(t, err)
	b, _, err := chaff(64)
	require.NoError(t, err)
	require.NotEqual(t, a.orderKey, b.orderKey)
	require.NotEqual(t, a.encKey, b.encKey)
}

// The decoy must not be smaller than the hidden payload in padding buckets:
// padding it up would show its holder a block too large for its length.
func TestLayersBucketRule(t *testing.T) {
	m := noisyRGBA(256, 256, 7)
	before := bytes.Clone(m.Pix)
	capacity := DeniableCapacityBytes(m, 1, 3)
	for _, tc := range []struct {
		decoy, hidden int
		ok            bool
	}{
		{10, 44, true}, {44, 10, true}, {10, 45, false}, {45, 108, true}, {45, 109, false},
		{1004, 1004, true}, {493, 1004, true}, {492, 1004, false},
		{capacity, capacity, true}, {capacity - 1, capacity, true},
	} {
		dl := Layer{Pass: []byte("d"), Payload: make([]byte, tc.decoy)}
		hl := Layer{Pass: []byte("h"), Payload: make([]byte, tc.hidden)}
		err := CheckLayers(m, tc.decoy, tc.hidden, 1, 3, false)
		if tc.ok {
			require.NoError(t, err, "decoy %d hidden %d", tc.decoy, tc.hidden)
			continue
		}
		require.ErrorContains(t, err, "use a larger decoy", "decoy %d hidden %d", tc.decoy, tc.hidden)
		require.ErrorContains(t, EncodeLayers(m, dl, hl, 1, 3), "use a larger decoy")
		require.Equal(t, before, m.Pix, "carrier modified on a rejected encode")
	}

	// The suggested size is the smallest that works.
	err := CheckLayers(m, 10, 1004, 1, 3, false)
	require.ErrorContains(t, err, "at least 493 bytes")
	require.NoError(t, CheckLayers(m, 493, 1004, 1, 3, false))

	// Every block has room for a sender tag, so authenticating the hidden
	// payload does not change which decoys are accepted.
	require.NoError(t, CheckLayers(m, 44, 44, 1, 3, true))
	require.ErrorContains(t, CheckLayers(m, 44, 45, 1, 3, true), "use a larger decoy")
}
