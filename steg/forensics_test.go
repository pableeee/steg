package steg_test

import (
	"bytes"
	"image"
	"testing"

	"github.com/pableeee/steg/steg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The footprints of a decoy and a hidden layer lie in opposite public groups,
// cover every pixel the encoder changed, and nothing outside them (and the
// salt pixels) changes.
func TestLayerFootprint(t *testing.T) {
	cover := noisyImage(64, 64, 7)
	m := image.NewRGBA(cover.Rect)
	copy(m.Pix, cover.Pix)
	require.NoError(t, steg.EncodeLayers(m,
		steg.Layer{Pass: []byte("decoy"), Payload: bytes.Repeat([]byte("d"), 300)},
		steg.Layer{Pass: []byte("hidden"), Payload: []byte("hidden text")}, 1, 3))

	g0, g1, err := steg.PublicGroups(m, 1, 3)
	require.NoError(t, err)
	inGroup := make([]int, 64*64)
	for i := range inGroup {
		inGroup[i] = -1 // salt pixels
	}
	for _, p := range g0 {
		inGroup[p] = 0
	}
	for _, p := range g1 {
		inGroup[p] = 1
	}

	gd, pd, err := steg.LayerFootprint(m, []byte("decoy"), 1, 3)
	require.NoError(t, err)
	gh, ph, err := steg.LayerFootprint(m, []byte("hidden"), 1, 3)
	require.NoError(t, err)
	assert.NotEqual(t, gd, gh)
	// The hidden block is padded to the decoy's: same footprint size.
	assert.Equal(t, len(pd), len(ph))

	touched := make([]bool, 64*64)
	for _, fp := range []struct {
		g  int
		px []uint32
	}{{gd, pd}, {gh, ph}} {
		for _, p := range fp.px {
			assert.Equal(t, fp.g, inGroup[p], "footprint pixel outside its group")
			touched[p] = true
		}
	}
	for i := range touched {
		if touched[i] || inGroup[i] == -1 {
			continue
		}
		assert.Equal(t, cover.Pix[4*i:4*i+4], m.Pix[4*i:4*i+4], "pixel %d changed outside both footprints", i)
	}

	_, _, err = steg.LayerFootprint(m, []byte("wrong"), 1, 3)
	assert.Error(t, err)
}

// A full-layout image reports group -1.
func TestLayerFootprintFull(t *testing.T) {
	m := noisyImage(32, 32, 8)
	require.NoError(t, steg.EncodeFull(m, []byte("p"), bytes.NewReader([]byte("x")), 1, 3))
	g, px, err := steg.LayerFootprint(m, []byte("p"), 1, 3)
	require.NoError(t, err)
	assert.Equal(t, -1, g)
	assert.NotEmpty(t, px)
}
