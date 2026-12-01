package steg

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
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
	// Read the plaintext salt from stream bits 0–127 and derive the keys. The
	// public partition depends only on the salt, so group 0, the first layout
	// tried, is prepared while Argon2id runs.
	order, k, err := prepareSalt(m, bitsPerChannel, channels, &salt, false)
	if err != nil {
		return nil, salt, err
	}
	part := cursors.NewPartition(order, k, salt[:])
	var g0 []uint32
	done := make(chan struct{})
	go func() {
		defer close(done)
		g0 = part.Group0()
	}()
	keys := deriveMainKeys(pass, salt[:])
	<-done

	// Grouped layout: the layer may be in either group. A try in the wrong
	// layout costs only the shuffle of the pixels of its length field: the
	// length decrypts to garbage and is rejected before the rest is shuffled.
	maxGroup := int64(CapacityBytes(m, bitsPerChannel, channels)) + 4
	if padded, err := tryStream(m, keys, g0, 0, 0, maxGroup, read, bitsPerChannel, channels); err == nil {
		return padded, salt, nil
	}
	// Group 0 may now be partly shuffled in place; Group1 does not read it.
	if padded, err := tryStream(m, keys, part.Group1(), 0, 0, maxGroup, read, bitsPerChannel, channels); err == nil {
		return padded, salt, nil
	}

	// Full layout, the only one before grouped images existed. The partition
	// shuffled order[k:] in place, so start again from the unshuffled order;
	// its public prefix, which holds the salt, is the same. Its error is the
	// one reported when every layout fails.
	b := m.Bounds()
	order, err = cursors.NewPixelOrder(b.Dx(), b.Dy(), k)
	if err != nil {
		return nil, salt, err
	}
	maxFull := int64(FullCapacityBytes(m, bitsPerChannel, channels)) + 4
	padded, err := tryStream(m, keys, order, k, saltBytes*8, maxFull, read, bitsPerChannel, channels)
	if err != nil {
		return nil, salt, err
	}
	return padded, salt, nil
}

// tryStream reads the container that starts at stream bit start of order,
// shuffling order in place under keys.orderKey from step from on, and only as
// far as needed: first the pixels of the 4-byte length field, then, if the
// length is plausible (at most maxPadded), the pixels up to the end of the
// container. It returns read's result on that prefix of the order. The pixels
// it shuffles are exactly the prefix of the complete order, so it reads what
// a read over the complete order would.
func tryStream(m draw.Image, keys mainKeys, order []uint32, from int, start, maxPadded int64,
	read streamReader, bitsPerChannel, channels int) ([]byte, error) {
	bpp := bitsPerChannel * channels
	sh := cursors.NewShuffler(order, from, keys.orderKey)
	need := pixelsFor(start+32, bpp, len(order))
	sh.Extend(need)
	n, err := peekLength(m, keys, order[:need], start, bitsPerChannel, channels)
	if err == nil && int64(n) <= maxPadded {
		need = pixelsFor(containerEnd(start, int64(n)), bpp, len(order))
		sh.Extend(need)
	}
	// With an implausible length the read below fails on it, with the same
	// error as a read over the complete order.
	return read(m, keys, stream{order: order[:need], start: start}, maxPadded, bitsPerChannel, channels)
}

// peekLength decrypts the container length field at stream bit start, without
// authenticating it: only to decide how much of the order a read needs.
func peekLength(m draw.Image, keys mainKeys, order []uint32, start int64,
	bitsPerChannel, channels int) (uint32, error) {
	cur, err := cursors.NewRNGCursor(m, cursorOptions(order, bitsPerChannel, channels, false)...)
	if err != nil {
		return 0, err
	}
	c, err := cipher.NewCipher(keys.nonce, keys.encKey)
	if err != nil {
		return 0, err
	}
	cm := cursors.CipherMiddleware(cur, c)
	if _, err = cm.Seek(start, io.SeekStart); err != nil {
		return 0, err
	}
	var b [4]byte
	if _, err = io.ReadFull(cursors.CursorAdapter(cm), b[:]); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(b[:]), nil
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
