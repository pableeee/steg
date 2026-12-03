package steg

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"image/draw"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pableeee/steg/cursors"
)

// groupOf reports which group of the grouped layout holds pass's layer in m,
// with the stream order it uses, or -1 if neither does.
func groupOf(t *testing.T, m draw.Image, pass []byte, bpc, ch int) (int, []uint32) {
	t.Helper()
	var salt [saltBytes]byte
	order, k, err := prepareSalt(m, bpc, ch, &salt, false)
	require.NoError(t, err)
	keys := deriveMainKeys(pass, salt[:])
	g0, g1 := cursors.PixelGroups(order, k, salt[:])
	maxGroup := int64(DeniableCapacityBytes(m, bpc, ch)) + 4
	for i, g := range [][]uint32{g0, g1} {
		s := groupStream(g, keys)
		if _, err := readStream(m, keys, s, maxGroup, bpc, ch); err == nil {
			return i, s.order
		}
	}
	return -1, nil
}

// TestGroupedFootprint encodes a decoy and a hidden payload and checks that
// they are in different groups and that the only pixels that changed are salt
// pixels and the stream prefix of each layer's group order: no layer writes
// outside its group, so the layers cannot damage each other.
func TestGroupedFootprint(t *testing.T) {
	for _, cfg := range []struct{ bpc, ch int }{{1, 3}, {2, 3}, {1, 1}, {3, 2}} {
		for _, parallel := range []bool{false, true} {
			t.Run(fmt.Sprintf("%dch_%dbpc_parallel=%v", cfg.ch, cfg.bpc, parallel), func(t *testing.T) {
				const w, h = 600, 500
				orig := noisyRGBA(w, h, 11)
				m := cloneRGBA(orig)
				decoy := Layer{Pass: []byte("decoy"), Payload: patternPayload(3000)}
				hidden := Layer{Pass: []byte("hidden"), Payload: patternPayload(100)}
				enc := EncodeLayers
				if parallel {
					enc = EncodeLayersParallel
				}
				require.NoError(t, enc(m, decoy, hidden, cfg.bpc, cfg.ch))

				bpp := cfg.bpc * cfg.ch
				k := saltPixels(bpp)
				allowed := make([]bool, w*h)
				salt, err := cursors.NewPixelOrder(w, h, k)
				require.NoError(t, err)
				for _, idx := range salt[:k] {
					allowed[idx] = true
				}
				groups := map[int]bool{}
				for _, l := range []Layer{decoy, hidden} {
					g, order := groupOf(t, m, l.Pass, cfg.bpc, cfg.ch)
					require.NotEqual(t, -1, g, "layer not found in either group")
					groups[g] = true
					// The hidden block is padded to the decoy's.
					bucket := paddedSize(len(decoy.Payload), DeniableCapacityBytes(m, cfg.bpc, cfg.ch))
					touched := ((4+bucket+sha256.Size)*8 + bpp - 1) / bpp
					for _, idx := range order[:touched] {
						allowed[idx] = true
					}
				}
				require.Len(t, groups, 2, "decoy and hidden layers must be in different groups")

				for i := 0; i < w*h; i++ {
					if !bytes.Equal(orig.Pix[4*i:4*i+4], m.Pix[4*i:4*i+4]) {
						require.True(t, allowed[i], "pixel %d outside salt and layer prefixes was modified", i)
					}
				}
			})
		}
	}
}

// TestGroupedSingleLayerGroupIsRandom checks that EncodeDeniable puts a single payload
// in either group, as EncodeLayers does with the decoy: if single payloads
// always went to one group, a decoy found in the other would betray a second
// layer. 24 encodes all landing in one group happen with probability 2^-23.
func TestGroupedSingleLayerGroupIsRandom(t *testing.T) {
	seen := map[int]int{}
	for i := 0; i < 24 && len(seen) < 2; i++ {
		m := noisyRGBA(64, 64, int64(i))
		require.NoError(t, EncodeDeniable(m, []byte("pw"), bytes.NewReader([]byte("x")), 1, 3))
		g, _ := groupOf(t, m, []byte("pw"), 1, 3)
		require.NotEqual(t, -1, g)
		seen[g]++
	}
	require.Len(t, seen, 2, "single payloads always went to the same group: %v", seen)
}

// TestFirstChunkShiftGrouped checks pixel alignment of parallel chunk
// boundaries for the grouped layout, whose payload starts at stream bit 32.
func TestFirstChunkShiftGrouped(t *testing.T) {
	for bpp := 1; bpp <= 24; bpp++ {
		shift := firstChunkShiftAt(bpp, 32)
		chunk := int64(lcmBytes(8, bpp) * 1024)
		for k := int64(0); k < 8; k++ {
			bit := 32 + (shift+k*chunk)*8
			require.Zero(t, bit%int64(bpp), "bpp %d boundary %d mid-pixel", bpp, k)
		}
	}
}
