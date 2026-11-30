package steg

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"image/draw"
	"io"

	"github.com/pableeee/steg/cipher"
	"github.com/pableeee/steg/cursors"
	"github.com/pableeee/steg/steg/container"
)

// Decode extracts the payload hidden in m under pass with the same settings,
// by Encode, EncodeParallel, EncodeLayers (either layer), EncodeFull or
// EncodeFullParallel. m must be an *image.RGBA or *image.NRGBA (see Encode);
// other types and invalid settings are rejected.
//
// Nothing in the image records the layout. Decode reads the salt, runs
// Argon2id once, and then tries group 0, group 1 and the full layout in turn;
// only the right one passes the HMAC check. Each try after the first costs a
// read, not another key derivation.
func Decode(m draw.Image, pass []byte, bitsPerChannel, channels int) ([]byte, error) {
	return decode(m, pass, bitsPerChannel, channels, readStream)
}

// streamReader reads and authenticates the container at s and returns its
// padded block; maxPadded bounds the unauthenticated length field.
type streamReader func(m draw.Image, keys mainKeys, s stream, maxPadded int64,
	bitsPerChannel, channels int) ([]byte, error)

// decode is Decode and DecodeParallel, which differ only in how they read a
// stream.
func decode(m draw.Image, pass []byte, bitsPerChannel, channels int, read streamReader) ([]byte, error) {
	padded, _, err := decodePadded(m, pass, bitsPerChannel, channels, read)
	if err != nil {
		return nil, err
	}
	return extractRealPayload(padded)
}

// decodePadded is decode up to the authenticated padded block (real-length
// prefix, payload, padding), returned with the salt it was keyed by, so that
// DecodeAuth can check a sender tag without a second Argon2id call.
func decodePadded(m draw.Image, pass []byte, bitsPerChannel, channels int,
	read streamReader) ([]byte, [saltBytes]byte, error) {
	var salt [saltBytes]byte
	if err := validateCarrier(m, bitsPerChannel, channels); err != nil {
		return nil, salt, err
	}
	if len(pass) == 0 {
		return nil, salt, fmt.Errorf("password must not be empty")
	}
	// Read the plaintext salt from stream bits 0–127 and derive the keys.
	order, k, err := prepareSalt(m, bitsPerChannel, channels, &salt, false)
	if err != nil {
		return nil, salt, err
	}
	keys := deriveMainKeys(pass, salt[:])

	// Grouped layout: the layer may be in either group.
	maxGroup := int64(CapacityBytes(m, bitsPerChannel, channels)) + 4
	g0, g1 := cursors.PixelGroups(order, k, salt[:])
	for _, g := range [][]uint32{g0, g1} {
		if padded, err := read(m, keys, groupStream(g, keys), maxGroup, bitsPerChannel, channels); err == nil {
			return padded, salt, nil
		}
	}

	// Full layout, the only one before grouped images existed. Its error is the
	// one reported when every layout fails.
	cursors.FinishPixelOrder(order, k, keys.orderKey)
	maxFull := int64(FullCapacityBytes(m, bitsPerChannel, channels)) + 4
	padded, err := read(m, keys, fullStream(order), maxFull, bitsPerChannel, channels)
	if err != nil {
		return nil, salt, err
	}
	return padded, salt, nil
}

// readStream reads and authenticates the container at s.start through the
// pixel order s.order under keys, and returns the padded block (real-length
// prefix, payload, padding). It is the mirror of writeStream. maxPadded is the
// largest padded block the layout can hold: 4 bytes (real-length prefix) plus
// its capacity; anything longer cannot have been written by the encoder.
func readStream(m draw.Image, keys mainKeys, s stream, maxPadded int64,
	bitsPerChannel, channels int) ([]byte, error) {
	cur, err := cursors.NewRNGCursor(m, cursorOptions(s.order, bitsPerChannel, channels, false)...)
	if err != nil {
		return nil, err
	}
	payloadCipher, err := cipher.NewCipher(keys.nonce, keys.encKey)
	if err != nil {
		return nil, err
	}
	payloadCM := cursors.CipherMiddleware(cur, payloadCipher)
	if _, err = payloadCM.Seek(s.start, io.SeekStart); err != nil {
		return nil, err
	}

	adapter := cursors.CursorAdapter(payloadCM)
	mac := hmac.New(sha256.New, keys.macKey)
	return container.ReadPayload(adapter, mac, int(maxPadded))
}
