package steg

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"image"
	"image/draw"

	"github.com/pableeee/steg/cursors"
)

// Layer is one payload of a layered encode: Payload hidden under Pass.
type Layer struct {
	Pass    []byte
	Payload []byte
}

// EncodeLayers hides two payloads in m, each under its own password: decoy
// and hidden. The usual use is deniability: under pressure the owner reveals
// the decoy password, and nothing in the image shows that another layer
// exists. Decode (or DecodeParallel) with a layer's password returns that
// layer's payload.
//
// Each layer owns one of the two disjoint pixel groups of the grouped layout,
// so the layers never share a pixel. The decoy goes to a group chosen at
// random and the hidden layer to the other one, exactly as EncodeDeniable places its
// single payload, so the decoy's group carries no information.
//
// The decoy must be at least as large as the hidden payload, in padding
// buckets: its padded block (paddedSize) must be at least the hidden
// payload's (CheckLayers). The hidden payload's block is then padded with
// random bytes to the decoy's length, so both groups carry streams of the
// same size, which is also what EncodeDeniable writes to the second group of a
// single-payload image (chaff). The decoy is never padded beyond its own
// bucket: whoever holds the decoy password sees its real length and its
// block, and a block larger than the length's bucket would prove that a
// hidden layer exists (docs/adr-002-deniable-layers.md).
//
// Passwords must be non-empty and distinct. m and the settings follow the same
// rules as EncodeDeniable; nothing is written unless every check passes.
func EncodeLayers(m draw.Image, decoy, hidden Layer, bitsPerChannel, channels int) error {
	return encodeGrouped(m, []Layer{decoy, hidden}, bitsPerChannel, channels, false, nil)
}

// EncodeLayersParallel is EncodeLayers with each layer written by the
// parallel worker pool of EncodeDeniableParallel. The image is the same as
// EncodeLayers would write.
func EncodeLayersParallel(m draw.Image, decoy, hidden Layer, bitsPerChannel, channels int) error {
	return encodeGrouped(m, []Layer{decoy, hidden}, bitsPerChannel, channels, true, nil)
}

// CheckLayers reports whether EncodeLayers (with authenticated, EncodeLayersAuth)
// accepts a decoyLen-byte decoy and a hiddenLen-byte hidden payload in m with
// these settings: each fits a group, and the decoy's padded block is at least
// as large as the hidden payload's (see EncodeLayers). The error names the
// smallest decoy that would do. The encoder runs the same check.
func CheckLayers(m image.Image, decoyLen, hiddenLen, bitsPerChannel, channels int, authenticated bool) error {
	b := m.Bounds()
	if err := validateSettings(b.Dx(), b.Dy(), bitsPerChannel, channels); err != nil {
		return err
	}
	reserve := 0
	if authenticated {
		reserve = AuthTagSize
	}
	capacity := DeniableCapacityBytes(m, bitsPerChannel, channels)
	if capacity <= 0 {
		return fmt.Errorf("steg: image too small to hold any payload")
	}
	if decoyLen > capacity {
		return fmt.Errorf("steg: decoy layer too large (%d bytes, capacity %d bytes per layer)", decoyLen, capacity)
	}
	if hiddenLen+reserve > capacity {
		return fmt.Errorf("steg: hidden layer too large (%d bytes, capacity %d bytes per layer)",
			hiddenLen, max(capacity-reserve, 0))
	}
	return checkLayerBuckets(paddedSize(decoyLen, capacity), paddedSize(hiddenLen, capacity))
}

// checkLayerBuckets rejects a decoy whose padded block is smaller than the
// hidden payload's: padding the decoy up would show its holder a block too
// large for its real length.
func checkLayerBuckets(decoyBlock, hiddenBlock int) error {
	if decoyBlock >= hiddenBlock {
		return nil
	}
	// The smallest payload whose bucket reaches hiddenBlock is one byte past
	// the bucket below it. hiddenBlock > MinPaddedBlock here.
	below := MinPaddedBlock
	for below*2 < hiddenBlock {
		below *= 2
	}
	return fmt.Errorf("steg: the decoy must be at least as large as the hidden payload "+
		"(padding blocks of %d and %d bytes): use a larger decoy, at least %d bytes",
		decoyBlock, hiddenBlock, below-3-AuthTagSize)
}

// encodeGrouped writes one or two layers in the grouped layout: one shared
// random salt in the public salt pixels, the public partition of the rest of
// the carrier into two groups (cursors.PixelGroups), and each layer in its
// own group under its own keys and secret order. Layer i goes to group
// (first + i) mod 2 with first a fair coin, so a single payload, a decoy and
// a hidden payload are each equally likely to be in either group.
//
// Both groups are always written, with streams of the same length. With two
// layers the hidden block is padded to the decoy's (checkLayerBuckets keeps
// the decoy the larger). With one, the other group gets chaff: a stream of
// that same length written by the same writer under fresh random keys and a
// random order, so it is the encryption of random data under a key no
// password derives, and it never decodes. Whoever reads one layer therefore
// sees the other group carry exactly what a hidden layer of the same size
// would, whether there is one or not.
//
// auth, when not nil, adds a sender tag to the main payload: the last layer,
// which is the single payload or the hidden one, never the decoy
// (docs/adr-003-deniable-sender-auth.md).
func encodeGrouped(m draw.Image, layers []Layer, bitsPerChannel, channels int,
	parallel bool, auth *SenderAuth) error {
	if err := validateCarrier(m, bitsPerChannel, channels); err != nil {
		return err
	}
	if len(layers) < 1 || len(layers) > 2 {
		return fmt.Errorf("steg: the grouped layout holds one or two layers, got %d", len(layers))
	}
	if err := auth.check(); err != nil {
		return err
	}
	mainLayer := len(layers) - 1
	capacity := DeniableCapacityBytes(m, bitsPerChannel, channels)
	padded := make([][]byte, len(layers))
	for i, l := range layers {
		reserve := 0
		if i == mainLayer {
			reserve = auth.reserve()
		}
		if len(l.Pass) == 0 {
			if len(layers) == 1 {
				return fmt.Errorf("password must not be empty")
			}
			return fmt.Errorf("steg: %s: password must not be empty", layerName(i))
		}
		if i > 0 && bytes.Equal(l.Pass, layers[0].Pass) {
			return fmt.Errorf("steg: the decoy and hidden layers must have different passwords")
		}
		if len(layers) > 1 && capacity > 0 && len(l.Payload)+reserve > capacity {
			if reserve > 0 {
				return fmt.Errorf("steg: %s too large to authenticate (%d bytes, capacity %d bytes per layer with the %d-byte sender tag)",
					layerName(i), len(l.Payload), max(capacity-reserve, 0), reserve)
			}
			return fmt.Errorf("steg: %s too large (%d bytes, capacity %d bytes per layer)",
				layerName(i), len(l.Payload), capacity)
		}
		p, err := buildPaddedPayload(l.Payload, reserve, capacity)
		if err != nil {
			return err
		}
		padded[i] = p
	}
	if len(layers) == 2 {
		if err := checkLayerBuckets(len(padded[0]), len(padded[1])); err != nil {
			return err
		}
		// Pad the hidden block to the decoy's length. The real-length prefix
		// bounds the payload, so decoders ignore the extra bytes, and a sender
		// tag stays right after the payload.
		extra := make([]byte, len(padded[0])-len(padded[1]))
		if _, err := rand.Read(extra); err != nil {
			return err
		}
		padded[1] = append(padded[1], extra...)
	}

	var coin [1]byte
	if _, err := rand.Read(coin[:]); err != nil {
		return err
	}
	first := int(coin[0] & 1)

	var salt [saltBytes]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return err
	}
	order, k, err := prepareSalt(m, bitsPerChannel, channels, &salt, true)
	if err != nil {
		return err
	}

	// The public partition depends only on the salt, so it runs while
	// Argon2id derives the keys. Both groups are always written.
	part := cursors.NewPartition(order, k, salt[:])
	var groups [2][]uint32
	done := make(chan struct{})
	go func() {
		defer close(done)
		groups[0] = part.Group0()
		groups[1] = part.Group1()
	}()
	keys := make([]mainKeys, len(layers), 2)
	for i, l := range layers {
		keys[i] = deriveMainKeys(l.Pass, salt[:])
	}
	<-done
	// The sender tag depends on the salt, which exists only now.
	if err := auth.fillTag(padded[mainLayer], len(layers[mainLayer].Payload), keys[mainLayer].salt[:]); err != nil {
		return err
	}
	if len(layers) == 1 {
		ck, block, err := chaff(len(padded[0]))
		if err != nil {
			return err
		}
		keys = append(keys, ck)
		padded = append(padded, block)
	}

	write := writeStream
	if parallel {
		write = writeStreamParallel
	}
	bpp := bitsPerChannel * channels
	for i := range keys {
		// Shuffle each group in place, and only as far as its container
		// reaches (cursors.Shuffler): the partition is complete, so nothing
		// else reads the group, and the pixels past the container are never
		// written.
		g := groups[(first+i)%2]
		need := pixelsFor(containerEnd(0, int64(len(padded[i]))), bpp, len(g))
		cursors.NewShuffler(g, 0, keys[i].orderKey).Extend(need)
		s := stream{order: g[:need], start: 0}
		if err := write(m, keys[i], s, padded[i], bitsPerChannel, channels); err != nil {
			return err
		}
	}
	return nil
}

// chaff returns what encodeGrouped writes to the group a single payload
// leaves free: keys drawn from crypto/rand instead of Argon2id, so no
// password reproduces them (a decoder's HMAC check fails on it like on any
// unused group), and a random block of blockLen bytes. Written through the
// same writer as a layer, it gives the group a container of the same length
// as the payload's, whose order, length field, block and tag are all
// pseudorandom, as a real layer's are to anyone without its password.
func chaff(blockLen int) (mainKeys, []byte, error) {
	var raw [16 + 32 + 4 + 32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return mainKeys{}, nil, err
	}
	k := mainKeys{
		encKey: raw[0:16],
		macKey: raw[16:48],
		nonce:  binary.BigEndian.Uint32(raw[48:52]),
	}
	copy(k.orderKey[:], raw[52:84])
	block := make([]byte, blockLen)
	if _, err := rand.Read(block); err != nil {
		return mainKeys{}, nil, err
	}
	return k, block, nil
}

// layerName names layer i of two in errors.
func layerName(i int) string {
	if i == 0 {
		return "decoy layer"
	}
	return "hidden layer"
}
