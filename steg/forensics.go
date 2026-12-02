package steg

import (
	"fmt"
	"image/draw"

	"github.com/pableeee/steg/cursors"
)

// The functions in this file expose what an adversary can learn about an
// image's layout, for steganalysis tooling (cmd/stegbench -layers). They do not
// change any image. Pixel indices are row-major over [0, Dx) × [0, Dy), offset
// by Bounds().Min on access, as everywhere in the format.

// PublicGroups returns the two pixel groups of the grouped layout of m, as any
// reader can compute them: the partition depends only on the plaintext salt
// and the settings, not on a password. For an image that was not written in
// the grouped layout the result is still a valid partition of the pixels after
// the salt, just not one any payload follows.
func PublicGroups(m draw.Image, bitsPerChannel, channels int) (g0, g1 []uint32, err error) {
	if err := validateCarrier(m, bitsPerChannel, channels); err != nil {
		return nil, nil, err
	}
	var salt [saltBytes]byte
	order, k, err := prepareSalt(m, bitsPerChannel, channels, &salt, false)
	if err != nil {
		return nil, nil, err
	}
	g0, g1 = cursors.PixelGroups(order, k, salt[:])
	return g0, g1, nil
}

// LayerFootprint locates the layer that pass decodes in m, the way an
// adversary who holds that password can: group is 0 or 1 for a grouped layer
// and -1 for a full-layout image, and pixels lists, in write order, every
// pixel the layer's stream occupies (container length, padded block and tag;
// for the full layout from bit 128 on, which can include the last salt pixel).
// Pixels the stream does not reach keep their cover values. It costs one
// Argon2id call, like Decode, and fails exactly when Decode would.
func LayerFootprint(m draw.Image, pass []byte, bitsPerChannel, channels int) (group int, pixels []uint32, err error) {
	if err := validateCarrier(m, bitsPerChannel, channels); err != nil {
		return 0, nil, err
	}
	if len(pass) == 0 {
		return 0, nil, fmt.Errorf("password must not be empty")
	}
	var salt [saltBytes]byte
	order, k, err := prepareSalt(m, bitsPerChannel, channels, &salt, false)
	if err != nil {
		return 0, nil, err
	}
	keys := deriveMainKeys(pass, salt[:])
	bpp := int64(bitsPerChannel * channels)

	span := func(s stream, padded []byte) []uint32 {
		bits := int64(4+len(padded)+32) * 8 // container length, block, tag
		from := s.start / bpp
		to := (s.start + bits - 1) / bpp
		return append([]uint32(nil), s.order[from:to+1]...)
	}

	maxGroup := int64(DeniableCapacityBytes(m, bitsPerChannel, channels)) + 4
	g0, g1 := cursors.PixelGroups(order, k, salt[:])
	for i, g := range [][]uint32{g0, g1} {
		s := groupStream(g, keys)
		if padded, err := readStream(m, keys, s, maxGroup, bitsPerChannel, channels); err == nil {
			return i, span(s, padded), nil
		}
	}
	cursors.FinishPixelOrder(order, k, keys.orderKey)
	s := fullStream(order)
	maxFull := int64(CapacityBytes(m, bitsPerChannel, channels)) + 4
	padded, err := readStream(m, keys, s, maxFull, bitsPerChannel, channels)
	if err != nil {
		return 0, nil, err
	}
	return -1, span(s, padded), nil
}
