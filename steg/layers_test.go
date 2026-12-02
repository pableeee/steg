package steg_test

import (
	"bytes"
	"image"
	"image/draw"
	"os"
	"path/filepath"
	"testing"

	"github.com/pableeee/steg/steg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type layersFn func(draw.Image, steg.Layer, steg.Layer, int, int) error

var layerEncoders = []struct {
	name string
	fn   layersFn
}{{"EncodeLayers", steg.EncodeLayers}, {"EncodeLayersParallel", steg.EncodeLayersParallel}}

var anyDecoders = []struct {
	name string
	fn   func(draw.Image, []byte, int, int) ([]byte, error)
}{{"Decode", steg.Decode}, {"DecodeParallel", steg.DecodeParallel}}

// Each layer must come back through the ordinary decoders, sequential and
// parallel, with its own password, for payloads of different sizes up to the
// grouped capacity: the layers own disjoint groups, so their sizes do not
// interact.
func TestEncodeLayersRoundTrip(t *testing.T) {
	for _, c := range []struct{ bpc, ch int }{{1, 3}, {1, 1}, {2, 2}, {8, 3}} {
		capacity := steg.DeniableCapacityForDims(256, 256, c.bpc, c.ch)
		for _, sizes := range [][2]int{{24, 16}, {5000, 16}, {16, 60}, {capacity, 0}, {capacity, capacity}} {
			if sizes[0] > capacity || sizes[1] > capacity {
				continue
			}
			decoy := subImagePayload(sizes[0])
			hidden := bytes.Repeat([]byte{0x5a}, sizes[1])
			for _, enc := range layerEncoders {
				m := noisyImage(256, 256, 1)
				require.NoError(t, enc.fn(m,
					steg.Layer{Pass: []byte("decoy-pass"), Payload: decoy},
					steg.Layer{Pass: []byte("hidden-pass"), Payload: hidden},
					c.bpc, c.ch), "%s %d bpc %d ch sizes %v", enc.name, c.bpc, c.ch, sizes)
				for _, dec := range anyDecoders {
					got, err := dec.fn(m, []byte("decoy-pass"), c.bpc, c.ch)
					require.NoError(t, err, "%s→%s decoy", enc.name, dec.name)
					require.Equal(t, decoy, got)
					got, err = dec.fn(m, []byte("hidden-pass"), c.bpc, c.ch)
					require.NoError(t, err, "%s→%s hidden", enc.name, dec.name)
					require.Equal(t, hidden, got)
					_, err = dec.fn(m, []byte("other-pass"), c.bpc, c.ch)
					require.Error(t, err)
				}
			}
		}
	}
}

// The grouped layout holds at most DeniableCapacityBytes per payload; Encode takes
// up to CapacityBytes, and Decode reads both.
func TestGroupedAndFullCapacity(t *testing.T) {
	const w, h, bpc, ch = 200, 150, 1, 3
	grouped := steg.DeniableCapacityForDims(w, h, bpc, ch)
	full := steg.CapacityForDims(w, h, bpc, ch)
	require.Greater(t, full, 2*grouped)

	m := noisyImage(w, h, 2)
	err := steg.EncodeDeniable(m, []byte("pw"), bytes.NewReader(make([]byte, grouped+1)), bpc, ch)
	require.ErrorContains(t, err, "payload too large")
	err = steg.EncodeLayers(m, steg.Layer{Pass: []byte("a"), Payload: []byte("x")},
		steg.Layer{Pass: []byte("b"), Payload: make([]byte, grouped+1)}, bpc, ch)
	require.ErrorContains(t, err, "hidden layer")

	payload := subImagePayload(full)
	require.NoError(t, steg.Encode(m, []byte("pw"), bytes.NewReader(payload), bpc, ch))
	got, err := steg.Decode(m, []byte("pw"), bpc, ch)
	require.NoError(t, err)
	require.Equal(t, payload, got)
}

func TestEncodeLayersRejectsBadInput(t *testing.T) {
	m := noisyImage(64, 64, 4)
	before := bytes.Clone(m.Pix)

	for _, tc := range []struct {
		decoy, hidden steg.Layer
		msg           string
	}{
		{steg.Layer{Pass: []byte("same"), Payload: []byte("a")}, steg.Layer{Pass: []byte("same"), Payload: []byte("b")}, "different passwords"},
		{steg.Layer{Pass: []byte("a"), Payload: []byte("a")}, steg.Layer{Payload: []byte("b")}, "must not be empty"},
		{steg.Layer{Payload: []byte("a")}, steg.Layer{Pass: []byte("b"), Payload: []byte("b")}, "must not be empty"},
		{steg.Layer{Pass: []byte("a"), Payload: make([]byte, 1<<20)}, steg.Layer{Pass: []byte("b")}, "decoy layer"},
	} {
		for _, enc := range layerEncoders {
			err := enc.fn(m, tc.decoy, tc.hidden, 1, 3)
			assert.ErrorContains(t, err, tc.msg, enc.name)
		}
	}
	assert.True(t, bytes.Equal(before, m.Pix), "carrier modified on rejected input")
}

// TestGroupedFormatFixture decodes both layers of a carrier written by the
// first build with the grouped layout. The file holds the raw RGBA Pix bytes
// of a 32×32 opaque image (3 channels × 1 bit). It predates chaff and the
// rule that the decoy's padding bucket be at least the hidden payload's (its
// decoy has a 64-byte block, its hidden layer a 128-byte one, which
// EncodeLayers now rejects), so it also pins that decoders still read such
// images. Regenerating it needs a hidden payload no larger than the decoy's
// bucket; do it only for a deliberate format change:
//
//	STEG_WRITE_FIXTURES=1 go test ./steg/ -run TestGroupedFormatFixture
func TestGroupedFormatFixture(t *testing.T) {
	const file = "v3_32x32_3ch_1bit_layers.rgba"
	decoy := "v3 grouped fixture: decoy layer."
	hidden := "v3 grouped fixture: hidden layer, a longer payload than the decoy."
	r := image.Rect(0, 0, 32, 32)
	path := filepath.Join("testdata", file)

	if os.Getenv("STEG_WRITE_FIXTURES") != "" {
		m := noisyImage(32, 32, 32)
		for x := 0; x < 32*32; x++ {
			m.Pix[4*x+3] = 255
		}
		require.NoError(t, steg.EncodeLayers(m,
			steg.Layer{Pass: []byte("decoy"), Payload: []byte(decoy)},
			steg.Layer{Pass: []byte("hidden"), Payload: []byte(hidden)}, 1, 3))
		require.NoError(t, os.WriteFile(path, m.Pix, 0o644))
	}

	pix, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Len(t, pix, 32*32*4)
	carriers := []draw.Image{
		&image.RGBA{Pix: pix, Stride: 32 * 4, Rect: r},
		&image.NRGBA{Pix: bytes.Clone(pix), Stride: 32 * 4, Rect: r},
	}
	for _, m := range carriers {
		for _, dec := range anyDecoders {
			got, err := dec.fn(m, []byte("decoy"), 1, 3)
			require.NoError(t, err, "%s as %T", dec.name, m)
			require.Equal(t, decoy, string(got))
			got, err = dec.fn(m, []byte("hidden"), 1, 3)
			require.NoError(t, err, "%s as %T", dec.name, m)
			require.Equal(t, hidden, string(got))
		}
	}
}

// CheckLayers reports invalid settings as EncodeLayers does, not as a carrier
// too small to hold a payload.
func TestCheckLayersInvalidSettings(t *testing.T) {
	m := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for _, s := range []struct{ bpc, ch int }{{9, 3}, {0, 3}, {1, 4}} {
		err := steg.CheckLayers(m, 100, 50, s.bpc, s.ch, false)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "too small", "bpc=%d ch=%d", s.bpc, s.ch)
	}
}
