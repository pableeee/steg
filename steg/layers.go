package steg

import (
	"bytes"
	"crypto/rand"
	"fmt"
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
// so the layers never share a pixel and any two payloads of up to
// CapacityBytes each fit, whatever their sizes. The decoy goes to a group
// chosen at random and the hidden layer to the other one, exactly as Encode
// places its single payload, so the decoy's group carries no information.
//
// Passwords must be non-empty and distinct. m and the settings follow the same
// rules as Encode; nothing is written unless every check passes.
func EncodeLayers(m draw.Image, decoy, hidden Layer, bitsPerChannel, channels int) error {
	return encodeGrouped(m, []Layer{decoy, hidden}, bitsPerChannel, channels, false, nil)
}

// EncodeLayersParallel is EncodeLayers with each layer written by the
// parallel worker pool of EncodeParallel. The image is the same as
// EncodeLayers would write.
func EncodeLayersParallel(m draw.Image, decoy, hidden Layer, bitsPerChannel, channels int) error {
	return encodeGrouped(m, []Layer{decoy, hidden}, bitsPerChannel, channels, true, nil)
}

// encodeGrouped writes one or two layers in the grouped layout: one shared
// random salt in the public salt pixels, the public partition of the rest of
// the carrier into two groups (cursors.PixelGroups), and each layer in its
// own group under its own keys and secret order. Layer i goes to group
// (first + i) mod 2 with first a fair coin, so a single payload, a decoy and
// a hidden payload are each equally likely to be in either group.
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
	capacity := CapacityBytes(m, bitsPerChannel, channels)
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
	// Argon2id derives the keys. Group 0 needs half of its steps, group 1 all
	// of them; a single payload in group 0 skips the second half.
	part := cursors.NewPartition(order, k, salt[:])
	needGroup1 := len(layers) == 2 || first == 1
	var groups [2][]uint32
	done := make(chan struct{})
	go func() {
		defer close(done)
		groups[0] = part.Group0()
		if needGroup1 {
			groups[1] = part.Group1()
		}
	}()
	keys := make([]mainKeys, len(layers))
	for i, l := range layers {
		keys[i] = deriveMainKeys(l.Pass, salt[:])
	}
	<-done
	// The sender tag depends on the salt, which exists only now.
	if err := auth.fillTag(padded[mainLayer], len(layers[mainLayer].Payload), keys[mainLayer].salt[:]); err != nil {
		return err
	}

	write := writeStream
	if parallel {
		write = writeStreamParallel
	}
	bpp := bitsPerChannel * channels
	for i := range layers {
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

// layerName names layer i of two in errors.
func layerName(i int) string {
	if i == 0 {
		return "decoy layer"
	}
	return "hidden layer"
}
