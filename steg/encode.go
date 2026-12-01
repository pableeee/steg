package steg

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"image/draw"
	"io"

	"github.com/pableeee/steg/cipher"
	"github.com/pableeee/steg/cursors"
	"github.com/pableeee/steg/steg/container"
)

// Encode hides the contents of r in m, keyed by pass, using the lowest
// bitsPerChannel bits (1..8) of the first channels channels (1 = R, 2 = R+G,
// 3 = R+G+B) of the pixels it writes.
//
// It uses the grouped layout, the default: after the salt pixels the carrier
// is split in two disjoint pixel groups, and the payload goes to one of them,
// chosen at random. The other group gets chaff: a stream of the same length
// written the same way under random keys, which no password decodes. An
// image written this way is meant to be indistinguishable from one written
// by EncodeLayers, whose decoy and hidden payloads occupy both groups with
// streams of that same length, so revealing this image's password says
// nothing about whether a second layer exists (see
// docs/adr-002-deniable-layers.md). The chaff doubles the pixels changed,
// which makes the image easier to tell from its cover. The payload may be up
// to CapacityBytes long, about half the carrier; EncodeFull uses the whole
// carrier and writes no chaff.
//
// The payload is padded with random bytes to a power-of-two bucket of at least
// MinPaddedBlock bytes (see paddedSize), or to the whole group when the bucket
// does not fit; only the pixels that stream prefix and the chaff map to are
// written, the rest of m is left untouched.
//
// m must be an *image.RGBA or *image.NRGBA: their 8-bit channels are modified
// in place and round-trip exactly, at any alpha. Any other type is rejected
// before a pixel is modified; convert it first, for example:
//
//	rgba := image.NewRGBA(src.Bounds())
//	draw.Draw(rgba, rgba.Bounds(), src, src.Bounds().Min, draw.Src)
//
// Invalid settings are rejected the same way. Decode and DecodeParallel read
// every layout.
func Encode(m draw.Image, pass []byte, r io.Reader, bitsPerChannel, channels int) error {
	payload, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return encodeGrouped(m, []Layer{{Pass: pass, Payload: payload}}, bitsPerChannel, channels, false, nil)
}

// EncodeFull hides the contents of r in m like Encode, but in the full layout:
// the payload's pixel order spans the whole carrier after the salt, so it may
// be up to FullCapacityBytes long, about twice CapacityBytes. This is the
// layout of every image written before the grouped layout existed. It offers
// no deniability: a payload larger than CapacityBytes can only be in the full
// layout, and a revealed full-layout payload leaves no room for a second one.
func EncodeFull(m draw.Image, pass []byte, r io.Reader, bitsPerChannel, channels int) error {
	return encodeFull(m, pass, r, bitsPerChannel, channels, false, nil)
}

// encodeFull is EncodeFull and EncodeFullParallel, plus a sender tag when auth
// is not nil (EncodeFullAuth, EncodeFullAuthParallel).
func encodeFull(m draw.Image, pass []byte, r io.Reader, bitsPerChannel, channels int,
	parallel bool, auth *SenderAuth) error {
	if err := validateCarrier(m, bitsPerChannel, channels); err != nil {
		return err
	}
	if err := auth.check(); err != nil {
		return err
	}
	realPayload, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	padded, err := buildPaddedPayload(realPayload, auth.reserve(), FullCapacityBytes(m, bitsPerChannel, channels))
	if err != nil {
		return err
	}

	// Write a fresh plaintext salt to stream bits 0–127, derive the keys from it,
	// and get the part of the full pixel order the container reaches.
	keys, points, err := prepareFullEncode(m, pass, len(padded), bitsPerChannel, channels)
	if err != nil {
		return err
	}
	// The sender tag depends on the salt, which exists only now.
	if err := auth.fillTag(padded, len(realPayload), keys.salt[:]); err != nil {
		return err
	}
	write := writeStream
	if parallel {
		write = writeStreamParallel
	}
	return write(m, keys, fullStream(points), padded, bitsPerChannel, channels)
}

// writeStream writes the encrypted container for padded (length, data, tag)
// at s.start through the pixel order s.order under keys. In the full layout
// the salt must already be in bits 0–127 (prepareEncode or prepareOrder).
func writeStream(m draw.Image, keys mainKeys, s stream, padded []byte, bitsPerChannel, channels int) error {
	cur, err := cursors.NewRNGCursor(m, cursorOptions(s.order, bitsPerChannel, channels, true)...)
	if err != nil {
		return err
	}
	payloadCipher, err := cipher.NewCipher(keys.nonce, keys.encKey)
	if err != nil {
		return err
	}
	payloadCM := cursors.CipherMiddleware(cur, payloadCipher)
	if _, err = payloadCM.Seek(s.start, io.SeekStart); err != nil {
		return err
	}

	adapter := cursors.CursorAdapter(payloadCM)
	mac := hmac.New(sha256.New, keys.macKey)
	return container.WritePayload(adapter, bytes.NewReader(padded), mac)
}
