package steg

import (
	"crypto/hmac"
	"crypto/sha256"
	"image/draw"
	"io"

	"github.com/pableeee/steg/cipher"
	"github.com/pableeee/steg/cursors"
	"github.com/pableeee/steg/steg/container"
)

// Decode extracts the payload Encode or EncodeParallel hid in m with the same
// pass and settings. m must be an *image.RGBA or *image.NRGBA (see Encode);
// other types and invalid settings are rejected.
func Decode(m draw.Image, pass []byte, bitsPerChannel, channels int) ([]byte, error) {
	padded, _, err := decodePadded(m, pass, bitsPerChannel, channels)
	if err != nil {
		return nil, err
	}
	return extractRealPayload(padded)
}

// decodePadded is Decode up to the authenticated padded block (real-length
// prefix, payload, padding), returned with the salt it was keyed by, so that
// DecodeAuth can check a sender tag without a second Argon2id call.
func decodePadded(m draw.Image, pass []byte, bitsPerChannel, channels int) ([]byte, [saltBytes]byte, error) {
	var none [saltBytes]byte
	if err := validateCarrier(m, bitsPerChannel, channels); err != nil {
		return nil, none, err
	}
	// Read the plaintext salt from stream bits 0–127, derive the keys from it,
	// and get the full pixel order.
	keys, points, err := prepareDecode(m, pass, bitsPerChannel, channels)
	if err != nil {
		return nil, none, err
	}

	cur, err := cursors.NewRNGCursor(m, cursorOptions(points, bitsPerChannel, channels, false)...)
	if err != nil {
		return nil, none, err
	}
	payloadCipher, err := cipher.NewCipher(keys.nonce, keys.encKey)
	if err != nil {
		return nil, none, err
	}
	payloadCM := cursors.CipherMiddleware(cur, payloadCipher)
	if _, err = payloadCM.Seek(saltBytes*8, io.SeekStart); err != nil {
		return nil, none, err
	}

	// The padded block is at most 4 bytes (real-length prefix) plus the image's
	// usable capacity (exactly that for full-fill images); anything longer
	// cannot have been written by Encode. Shorter, bucketed blocks are accepted.
	maxPadded := CapacityBytes(m, bitsPerChannel, channels) + 4

	adapter := cursors.CursorAdapter(payloadCM)
	mac := hmac.New(sha256.New, keys.macKey)
	padded, err := container.ReadPayload(adapter, mac, maxPadded)
	if err != nil {
		return nil, none, err
	}
	return padded, keys.salt, nil
}
