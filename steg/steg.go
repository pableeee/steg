package steg

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"image"
	"image/draw"
	"io"
	"math"

	"github.com/pableeee/steg/cursors"
	"golang.org/x/crypto/argon2"
)

// validateCarrier checks everything about the carrier and the settings that
// every encode and decode entry point needs before it touches a pixel: the
// image type (see Encode) and validateSettings on its dimensions.
func validateCarrier(m image.Image, bitsPerChannel, channels int) error {
	if err := cursors.CheckImage(m); err != nil {
		return fmt.Errorf("steg: %w", err)
	}
	b := m.Bounds()
	return validateSettings(b.Dx(), b.Dy(), bitsPerChannel, channels)
}

// validateSettings checks the encoding settings and the carrier dimensions:
// bitsPerChannel in 1..8, channels in 1..3, positive dimensions, at most
// cursors.MaxPixels pixels (the order indexes pixels with uint32), and a
// capacity the format can describe (the container length field is a uint32).
// The pixel limit keeps the capacity in bits below 2^32 × 24, far inside int64.
func validateSettings(w, h, bitsPerChannel, channels int) error {
	if bitsPerChannel < 1 || bitsPerChannel > 8 {
		return fmt.Errorf("steg: bits per channel must be between 1 and 8, got %d", bitsPerChannel)
	}
	if channels < 1 || channels > 3 {
		return fmt.Errorf("steg: channels must be between 1 and 3 (1=R, 2=R+G, 3=R+G+B), got %d", channels)
	}
	if w <= 0 || h <= 0 {
		return fmt.Errorf("steg: invalid image dimensions %dx%d", w, h)
	}
	n, err := cursors.PixelCount(w, h)
	if err != nil {
		return fmt.Errorf("steg: image %dx%d is too large: at most %d pixels are supported",
			w, h, int64(cursors.MaxPixels))
	}
	totalBytes := int64(n) * int64(channels*bitsPerChannel) / 8
	// The container length field covers the 4-byte real-length prefix plus the
	// capacity: totalBytes - Overhead + 4.
	if totalBytes-Overhead+4 > math.MaxUint32 || totalBytes > math.MaxInt {
		return fmt.Errorf("steg: image %dx%d at %d channel(s) × %d bit(s) holds %d bytes, "+
			"more than the format's 4 GiB limit; use fewer channels or bits per channel",
			w, h, channels, bitsPerChannel, totalBytes)
	}
	return nil
}

// cursorOptions builds the RNGCursor option slice for the given configuration.
// channels: 1 = R only, 2 = R+G, 3 = R+G+B. order is the traversal order from
// prepareEncode/prepareDecode; it is shared, never copied or modified.
//
// write selects LSB matching (±1 embedding) for cursors that write: every
// encode path passes true, every decode path false. Matching only changes how
// a mismatching bit is written (the byte moves ±1 at random instead of to its
// pair partner); bit 0 ends up the same, so decoding is unaffected. It applies
// at 1 bit per channel only; with more bits the cursor uses plain replacement.
func cursorOptions(order []uint32, bitsPerChannel, channels int, write bool) []cursors.Option {
	opts := []cursors.Option{
		cursors.WithSharedPoints(order),
		cursors.WithBitsPerChannel(bitsPerChannel),
	}
	if write {
		opts = append(opts, cursors.WithLSBMatching())
	}
	if channels >= 2 {
		opts = append(opts, cursors.UseGreenBit())
	}
	if channels >= 3 {
		opts = append(opts, cursors.UseBlueBit())
	}
	return opts
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

func lcm(a, b int) int         { return a / gcd(a, b) * b }
func lcmBytes(bpb, bc int) int { return lcm(bpb, bc) / bpb }

// saltBytes is the size of the plaintext random salt at the start of the stream.
const saltBytes = 16

// saltPixels returns k = ceil(128 / bitsPerPixel), the number of pixels that
// hold salt bits. They are the public prefix of the traversal order. The last
// of them may also hold the first bits of the encrypted container.
func saltPixels(bitsPerPixel int) int {
	return (saltBytes*8 + bitsPerPixel - 1) / bitsPerPixel
}

// mainKeys is everything derived from the password and the per-image salt.
type mainKeys struct {
	encKey   []byte   // AES-128 key for the payload stream cipher
	macKey   []byte   // HMAC-SHA256 key for the container tag
	nonce    uint32   // CTR nonce for the payload stream cipher
	orderKey [32]byte // ChaCha8 key for the secret part of the pixel order
	// salt is the per-image salt the keys were derived from. Sender
	// authentication (auth.go) mixes it into its own key, so every image's
	// authentication key differs.
	salt [saltBytes]byte
}

// deriveMainKeys stretches pass using Argon2id with the per-image random salt.
// Output layout (84 bytes): [0:16] encKey, [16:48] macKey, [48:52] nonce
// (big-endian uint32), [52:84] orderKey.
func deriveMainKeys(pass, salt []byte) mainKeys {
	derived := argon2.IDKey(pass, salt, 2, 64*1024, 4, 84)
	k := mainKeys{
		encKey: derived[0:16],
		macKey: derived[16:48],
		nonce:  binary.BigEndian.Uint32(derived[48:52]),
	}
	copy(k.orderKey[:], derived[52:84])
	copy(k.salt[:], salt)
	return k
}

// prepareEncode writes a fresh random salt to the public salt pixels of m,
// derives the main keys from it, and returns them with the complete pixel
// order. prepareDecode is its mirror. Both the sequential and the parallel
// paths obtain their order here and nowhere else, so they cannot drift apart.
func prepareEncode(m draw.Image, pass []byte, bitsPerChannel, channels int) (mainKeys, []uint32, error) {
	var salt [saltBytes]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return mainKeys{}, nil, err
	}
	return prepareOrder(m, pass, bitsPerChannel, channels, &salt, true)
}

// prepareDecode reads the salt from the public salt pixels of m, derives the
// main keys from it, and returns them with the complete pixel order.
func prepareDecode(m draw.Image, pass []byte, bitsPerChannel, channels int) (mainKeys, []uint32, error) {
	var salt [saltBytes]byte
	return prepareOrder(m, pass, bitsPerChannel, channels, &salt, false)
}

// prepareOrder computes the public prefix of the order, writes salt to it (or
// reads salt from it), runs Argon2id on the salt, and finishes the order with
// the derived orderKey: the full layout. The caller must have run
// validateCarrier.
func prepareOrder(m draw.Image, pass []byte, bitsPerChannel, channels int,
	salt *[saltBytes]byte, write bool) (mainKeys, []uint32, error) {
	if len(pass) == 0 {
		return mainKeys{}, nil, fmt.Errorf("password must not be empty")
	}
	order, k, err := prepareSalt(m, bitsPerChannel, channels, salt, write)
	if err != nil {
		return mainKeys{}, nil, err
	}
	keys := deriveMainKeys(pass, salt[:])
	cursors.FinishPixelOrder(order, k, keys.orderKey)
	return keys, order, nil
}

// prepareFullEncode is prepareEncode for an encoder that knows how long its
// container is: it writes a fresh salt, derives the keys, and shuffles only
// the part of the full order the container reaches (cursors.Shuffler), which
// it returns. The pixels it does not shuffle are never written, and the
// prefix it returns is identical to the prefix of the complete order, so the
// image is the same as with prepareEncode; the cost follows the payload
// instead of the carrier.
func prepareFullEncode(m draw.Image, pass []byte, paddedLen, bitsPerChannel, channels int) (mainKeys, []uint32, error) {
	if len(pass) == 0 {
		return mainKeys{}, nil, fmt.Errorf("password must not be empty")
	}
	var salt [saltBytes]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return mainKeys{}, nil, err
	}
	order, k, err := prepareSalt(m, bitsPerChannel, channels, &salt, true)
	if err != nil {
		return mainKeys{}, nil, err
	}
	keys := deriveMainKeys(pass, salt[:])
	need := pixelsFor(containerEnd(saltBytes*8, int64(paddedLen)), bitsPerChannel*channels, len(order))
	cursors.NewShuffler(order, k, keys.orderKey).Extend(need)
	return keys, order[:need], nil
}

// containerEnd returns the stream bit just past a container that starts at
// stream bit start and holds a padded block of paddedLen bytes: the 4-byte
// length field, the block and the 32-byte tag.
func containerEnd(start, paddedLen int64) int64 {
	return start + 8*(4+paddedLen+32)
}

// pixelsFor returns how many pixels of an order hold stream bits [0, bits)
// at bitsPerPixel, at most n (the length of the order).
func pixelsFor(bits int64, bitsPerPixel, n int) int {
	p := (bits + int64(bitsPerPixel) - 1) / int64(bitsPerPixel)
	if p > int64(n) {
		return n
	}
	return int(p)
}

// prepareSalt computes the public prefix of the order and writes salt to it
// (or reads salt from it) through a raw, unencrypted cursor. It returns the
// order with its first k = saltPixels entries final and the rest not yet
// shuffled: FinishPixelOrder turns it into the full layout, PixelGroups into
// the grouped one. The caller must have run validateCarrier.
func prepareSalt(m draw.Image, bitsPerChannel, channels int,
	salt *[saltBytes]byte, write bool) ([]uint32, int, error) {
	k := saltPixels(bitsPerChannel * channels)
	b := m.Bounds()
	order, err := cursors.NewPixelOrder(b.Dx(), b.Dy(), k)
	if err != nil {
		return nil, 0, fmt.Errorf("steg: image too small: %w", err)
	}

	// Stream bits 0–127 all live in order[:k], which is already final. The
	// cursor is dropped before order[k:] are shuffled under it.
	cur, err := cursors.NewRNGCursor(m, cursorOptions(order, bitsPerChannel, channels, write)...)
	if err != nil {
		return nil, 0, err
	}
	rw := cursors.CursorAdapter(cur)
	if write {
		_, err = rw.Write(salt[:])
	} else {
		_, err = io.ReadFull(rw, salt[:])
	}
	if err != nil {
		return nil, 0, err
	}
	return order, k, nil
}

// stream is where one container lives: the pixel order its stream bits map
// to (stream bit b in pixel order[b / bitsPerPixel]) and the stream bit at
// which the container length field starts. In the full layout the order
// begins with the salt pixels and the container starts at bit 128, right after
// the salt, possibly inside the last salt pixel. In the grouped layout the
// order is the layer's group alone and the container starts at bit 0, so no
// two layers ever share a pixel.
type stream struct {
	order []uint32
	start int64
}

// fullStream is the full layout: order from prepareOrder (or FinishPixelOrder).
func fullStream(order []uint32) stream {
	return stream{order: order, start: saltBytes * 8}
}

// groupStream is one layer of the grouped layout: group from PixelGroups,
// ordered by the layer's own orderKey, as a complete copy. The encoder and
// decoder shuffle groups in place and only as far as the container reaches
// (encodeGrouped, tryStream); tests use groupStream as the reference they
// must agree with.
func groupStream(group []uint32, keys mainKeys) stream {
	return stream{order: cursors.ShuffleGroup(group, keys.orderKey), start: 0}
}

// Overhead is the number of bytes an image in the full layout spends on
// framing: 16 (plaintext salt) + 4 (container length) + 4 (embedded
// real-length prefix) + 32 (HMAC-SHA256 tag).
const Overhead = 56

// LayerOverhead is the number of bytes each layer of the grouped layout spends
// on framing inside its group: 4 (container length) + 4 (real-length prefix)
// + 32 (HMAC-SHA256 tag). The salt sits outside the groups and is shared.
const LayerOverhead = 40

// DeniableCapacityBytes returns the maximum real payload size, in bytes, of
// one layer of the grouped layout (EncodeDeniable, EncodeDeniableParallel,
// EncodeLayers): the pixels after the salt are split in two groups and a layer
// owns one of them. It is a little under half of CapacityBytes. Zero cases as
// for CapacityBytes.
func DeniableCapacityBytes(m image.Image, bitsPerChannel, channels int) int {
	b := m.Bounds()
	return DeniableCapacityForDims(b.Dx(), b.Dy(), bitsPerChannel, channels)
}

// DeniableCapacityForDims is DeniableCapacityBytes for an image whose
// dimensions are known but which has not been decoded yet.
func DeniableCapacityForDims(w, h, bitsPerChannel, channels int) int {
	if validateSettings(w, h, bitsPerChannel, channels) != nil {
		return 0
	}
	bpp := channels * bitsPerChannel
	rest := int64(w)*int64(h) - int64(saltPixels(bpp))
	if rest <= 0 {
		return 0
	}
	// Both groups get the capacity of the smaller one, floor(rest/2) pixels,
	// so a payload fits whichever group it lands in.
	total := int(rest / 2 * int64(bpp) / 8)
	if total <= LayerOverhead {
		return 0
	}
	return total - LayerOverhead
}

// CapacityBytes returns the maximum real payload size, in bytes, of the full
// layout, the default one (Encode, EncodeParallel), which spends the whole
// carrier on one payload. It returns 0 for images too small to hold the
// framing and for settings or dimensions Encode rejects (bitsPerChannel
// outside 1..8, channels outside 1..3, too many pixels). It looks only at m's
// bounds, not its type.
//
// CapacityBytes, CapacityForDims, DeniableCapacityBytes and
// DeniableCapacityForDims are the single source of truth for capacity; callers
// must not reimplement the arithmetic, or they will drift from the encoder and
// produce payloads it rejects.
func CapacityBytes(m image.Image, bitsPerChannel, channels int) int {
	b := m.Bounds()
	return CapacityForDims(b.Dx(), b.Dy(), bitsPerChannel, channels)
}

// CapacityForDims is CapacityBytes for an image whose dimensions are
// known but which has not been decoded yet.
func CapacityForDims(w, h, bitsPerChannel, channels int) int {
	if validateSettings(w, h, bitsPerChannel, channels) != nil {
		return 0
	}
	// validateSettings guarantees this fits an int.
	total := int(int64(w) * int64(h) * int64(channels*bitsPerChannel) / 8)
	if total <= Overhead {
		return 0
	}
	return total - Overhead
}

// MinPaddedBlock is the smallest padded block the encoder writes when the
// carrier can hold more: every payload of up to MinPaddedBlock-4-AuthTagSize
// bytes (44) looks the same.
//
// It is small on purpose. Detectability is driven by the embedding rate, and
// a floor is paid by every short message: measured with cmd/stegbench on
// BOSSbase (512×512, one channel, SPAM + FLD ensemble), a 4096-byte floor
// (0.127 bpp) is detected with P_E ≈ 0.15, 256 bytes with 0.39 and 64 bytes
// with 0.45. Below 64 the 52 bytes of salt, length and tag dominate the stream
// and a smaller floor buys almost nothing (0.46 at 32). The price is that
// payload sizes are distinguishable in finer steps below 4 KiB.
const MinPaddedBlock = 64

// paddedSize returns the length of the padded block (the 4-byte real-length
// prefix, the payload and the random padding) that the encoder writes for a
// realLen-byte payload into a carrier or group of the given capacity
// (DeniableCapacityBytes or CapacityBytes).
//
// The block is rounded up to a power-of-two bucket of at least MinPaddedBlock
// bytes: max(MinPaddedBlock, nextPowerOfTwo(4 + realLen + AuthTagSize)). If
// that bucket does not fit the carrier, the block is capacity + 4 bytes, i.e.
// the carrier is filled completely, as for payloads near capacity or carriers
// whose capacity + 4 is below MinPaddedBlock. Only the stream prefix up to the
// end of the tag is written; every pixel past it keeps its original value.
//
// The bucket always leaves room for a sender tag, whether or not the payload
// carries one. Whoever holds the password sees the real length and the block
// length; if only authenticated payloads were sized for the tag, a block one
// bucket larger than the length alone needs would reveal that a tag is there
// (docs/adr-003-deniable-sender-auth.md). The block depends on the length
// only, and the tag stays hidden in the padding.
//
// The bucket leaks only the order of magnitude of the payload size, through the
// (encrypted) container length and through the embedding rate a steganalyst
// could estimate. Above the floor it costs at most twice the bits an unpadded
// payload would change; payloads of up to MinPaddedBlock-4-AuthTagSize bytes
// all write MinPaddedBlock. The caller must have checked realLen <= capacity.
func paddedSize(realLen, capacity int) int {
	full := int64(capacity) + 4
	need := int64(realLen) + 4 + AuthTagSize
	bucket := int64(MinPaddedBlock)
	for bucket < need && bucket < full {
		bucket <<= 1
	}
	if bucket > full {
		return int(full)
	}
	return int(bucket)
}

// PaddedBlockSize is the padded block (real-length prefix, payload and
// padding, without the container's length field and HMAC) the encoders write
// for a payloadLen-byte payload into a layout of the given capacity
// (CapacityBytes, or DeniableCapacityBytes for a group). For tools that model
// the encoder's embedding rate, such as cmd/stegbench.
func PaddedBlockSize(payloadLen, capacity int) int { return paddedSize(payloadLen, capacity) }

// buildPaddedPayload prepends a 4-byte LE real-length prefix and appends random
// padding up to paddedSize bytes, so the payload size is hidden within its
// power-of-two bucket. capacity is the layout's DeniableCapacityBytes or
// CapacityBytes. The returned slice is passed directly to
// container.WritePayload.
//
// reserve is the number of padding bytes right after the payload that the
// caller will overwrite (AuthTagSize for an authenticated encode, else 0): the
// payload must leave that much room in the layout. It does not change the
// block length, which paddedSize already sizes with room for a tag. The
// reserved bytes are random until overwritten.
func buildPaddedPayload(payload []byte, reserve, capacity int) ([]byte, error) {
	if capacity <= 0 {
		return nil, fmt.Errorf("steg: image too small to hold any payload")
	}
	if len(payload)+reserve > capacity {
		if reserve > 0 {
			return nil, fmt.Errorf("steg: payload too large to authenticate (%d bytes, capacity %d bytes with the %d-byte sender tag)",
				len(payload), max(capacity-reserve, 0), reserve)
		}
		return nil, fmt.Errorf("steg: payload too large (%d bytes, capacity %d bytes)", len(payload), capacity)
	}
	// Layout: [4B real-length][real-payload][random padding] = paddedSize bytes,
	// at most 4 + capacity. Container then writes:
	// [4B container-length][data][32B HMAC].
	out := make([]byte, paddedSize(len(payload), capacity))
	binary.LittleEndian.PutUint32(out[:4], uint32(len(payload)))
	copy(out[4:], payload)
	if _, err := rand.Read(out[4+len(payload):]); err != nil {
		return nil, err
	}
	return out, nil
}

// extractRealPayload recovers the original payload from the padded buffer returned
// by container.ReadPayload. The first 4 bytes are the LE-encoded real length.
func extractRealPayload(padded []byte) ([]byte, error) {
	if len(padded) < 4 {
		return nil, fmt.Errorf("steg: padded payload too short")
	}
	realLen := binary.LittleEndian.Uint32(padded[:4])
	if int(realLen) > len(padded)-4 {
		return nil, fmt.Errorf("steg: corrupt payload: real length %d exceeds data", realLen)
	}
	return padded[4 : 4+realLen], nil
}
