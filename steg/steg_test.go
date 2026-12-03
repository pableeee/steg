package steg

import (
	"bytes"
	"image"
	"image/draw"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// layoutEncoders are the single-payload layoutEncoders of both layouts: full (the
// default) and grouped.
var layoutEncoders = []struct {
	name string
	fn   func(m draw.Image, pass []byte, r io.Reader, bitsPerChannel, channels int) error
}{{"full", Encode}, {"grouped", EncodeDeniable}}

func TestEncodeDecode(t *testing.T) {
	for _, e := range layoutEncoders {
		t.Run(e.name, func(t *testing.T) { testEncodeDecode(t, e.fn) })
	}
}

func testEncodeDecode(t *testing.T, enc func(draw.Image, []byte, io.Reader, int, int) error) {
	pass := []byte("test")
	payload := []byte("test payload")

	t.Run("should be able to retrieve the payload from the encoded image", func(t *testing.T) {
		img := image.NewRGBA(image.Rect(0, 0, 100, 50))
		err := enc(img, pass, bytes.NewReader(payload), 1, 3)
		require.NoError(t, err)

		decoded, err := Decode(img, pass, 1, 3)
		require.NoError(t, err)

		assert.Equal(t, payload, decoded)
	})

	t.Run("should fail to retrieve the payload on a wrong password", func(t *testing.T) {
		img := image.NewRGBA(image.Rect(0, 0, 100, 50))
		err := enc(img, pass, bytes.NewReader(payload), 1, 3)
		require.NoError(t, err)

		_, err = Decode(img, []byte("wrong pass"), 1, 3)
		require.Error(t, err)
	})

	t.Run("should fail to write the payload on a small image", func(t *testing.T) {
		img := image.NewRGBA(image.Rect(0, 0, 1, 5))
		err := enc(img, pass, bytes.NewReader(payload), 1, 3)
		require.Error(t, err)
	})
}

func TestMultiBitRoundTrip(t *testing.T) {
	for _, e := range layoutEncoders {
		t.Run(e.name, func(t *testing.T) { testMultiBitRoundTrip(t, e.fn) })
	}
}

func testMultiBitRoundTrip(t *testing.T, enc func(draw.Image, []byte, io.Reader, int, int) error) {
	pass := []byte("multibit-pass")
	// 100×100 image: a few KB in either layout at N=1; 13 bytes fits easily for all N.
	payload := []byte("hello, world!")

	for _, n := range []int{1, 2, 4, 8} {
		n := n
		t.Run("roundtrip", func(t *testing.T) {
			img := image.NewRGBA(image.Rect(0, 0, 100, 100))
			err := enc(img, pass, bytes.NewReader(payload), n, 3)
			require.NoError(t, err)

			got, err := Decode(img, pass, n, 3)
			require.NoError(t, err)
			assert.Equal(t, payload, got)
		})
	}

	t.Run("wrong bitsPerChannel is detectable", func(t *testing.T) {
		img := image.NewRGBA(image.Rect(0, 0, 100, 100))
		err := enc(img, pass, bytes.NewReader(payload), 2, 3)
		require.NoError(t, err)

		_, err = Decode(img, pass, 1, 3)
		require.Error(t, err, "decoding with wrong bitsPerChannel should fail MAC verification")
	})
}
