// Package stegweb is the encode/decode logic of the browser app
// (cmd/stegwasm, web/ and extension/), on bytes instead of files and flags.
// It follows cmd/steg: the full layout by default, the grouped one with
// Deniable or a decoy, optional sender authentication with ssh-ed25519 keys,
// size checks before any key derivation, and an encode that is returned only
// after its PNG decodes back to every payload.
//
// Images are decoded here from their file bytes (PNG, BMP or TIFF), never by
// the browser: drawing an image on a canvas may colour-manage it or
// premultiply its alpha, which changes the low bits that carry the payload.
package stegweb

import (
	"bytes"
	"crypto/ecdh"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"strings"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"

	"github.com/pableeee/steg/sshkey"
	"github.com/pableeee/steg/steg"
)

// Settings are the embedding settings; the zero value means the CLI defaults
// (1 bit per channel, 3 channels). Decoding needs the settings of the encode.
type Settings struct {
	BitsPerChannel int
	Channels       int
}

func (s Settings) resolve() (bpc, ch int, err error) {
	bpc, ch = s.BitsPerChannel, s.Channels
	if bpc == 0 {
		bpc = 1
	}
	if ch == 0 {
		ch = 3
	}
	if bpc < 1 || bpc > 8 {
		return 0, 0, fmt.Errorf("bits per channel must be between 1 and 8, got %d", bpc)
	}
	if ch < 1 || ch > 3 {
		return 0, 0, fmt.Errorf("channels must be between 1 and 3, got %d", ch)
	}
	return bpc, ch, nil
}

// ErrNothingFound is what Decode returns when no payload verifies: a wrong
// password, different settings, an image with no steg data, or one that was
// modified (recompressed, resized) after encoding. They cannot be told apart.
var ErrNothingFound = errors.New("nothing found: wrong password, different settings, " +
	"or the image was changed after encoding (recompressed or resized)")

// ErrPassphraseNeeded is returned when an SSH private key is encrypted and no
// passphrase was given, so the caller can ask for one and retry.
var ErrPassphraseNeeded = errors.New("the SSH private key is encrypted: enter its passphrase")

// Capacity is how much fits in an image, per layout, in bytes.
type Capacity struct {
	Width, Height int
	// Full is the default layout; Deniable is per payload in the grouped
	// layout (the decoy and the hidden payload each get this much).
	Full, Deniable int
	// FullAuth and DeniableAuth leave room for the 16-byte sender tag.
	FullAuth, DeniableAuth int
}

// ImageCapacity decodes an image and reports its capacity.
func ImageCapacity(img []byte, s Settings) (Capacity, error) {
	bpc, ch, err := s.resolve()
	if err != nil {
		return Capacity{}, err
	}
	src, err := decodeImage(img)
	if err != nil {
		return Capacity{}, err
	}
	b := src.Bounds()
	return Capacity{
		Width:        b.Dx(),
		Height:       b.Dy(),
		Full:         max(0, steg.CapacityBytes(src, bpc, ch)),
		Deniable:     max(0, steg.DeniableCapacityBytes(src, bpc, ch)),
		FullAuth:     max(0, steg.AuthCapacityBytes(src, bpc, ch)),
		DeniableAuth: max(0, steg.DeniableAuthCapacityBytes(src, bpc, ch)),
	}, nil
}

// EncodeRequest is one encode. Payload, Password and Carrier are required;
// the rest is optional.
type EncodeRequest struct {
	Carrier  []byte // PNG, BMP or TIFF file bytes; must be fully opaque
	Payload  []byte
	Password []byte

	// Deniable selects the grouped layout (CLI --deniable). A decoy implies it.
	Deniable bool
	// HasDecoy adds Decoy under DecoyPassword in the other group (CLI
	// --decoy-input). The decoy must be at least as large as Payload, in
	// padding buckets, and the passwords must differ.
	HasDecoy      bool
	Decoy         []byte
	DecoyPassword []byte

	// Sender authentication (CLI --auth-key with --to): the sender's
	// ssh-ed25519 private key file, its passphrase if encrypted, and the
	// recipient's public key in authorized_keys form (exactly one
	// ssh-ed25519 key). Set AuthKey and Recipient together or neither.
	AuthKey        []byte
	AuthPassphrase []byte
	Recipient      []byte

	Settings
}

// Encode hides the payload and returns the stego image as PNG bytes, after
// checking that those bytes decode back to every payload (and carry the
// sender tag, when authenticated).
func Encode(r EncodeRequest) ([]byte, error) {
	bpc, ch, err := r.resolve()
	if err != nil {
		return nil, err
	}
	if len(r.Password) == 0 {
		return nil, errors.New("a password is required")
	}
	if r.HasDecoy {
		if len(r.DecoyPassword) == 0 {
			return nil, errors.New("the decoy needs its own password")
		}
		if bytes.Equal(r.DecoyPassword, r.Password) {
			return nil, errors.New("the decoy password must differ from the main password")
		}
	}
	src, err := decodeImage(r.Carrier)
	if err != nil {
		return nil, err
	}
	if !isOpaque(src) {
		return nil, errors.New("the carrier has transparent pixels, which cannot hold hidden data reliably: " +
			"flatten it onto an opaque background first")
	}
	auth, err := senderAuth(r.AuthKey, r.AuthPassphrase, r.Recipient)
	if err != nil {
		return nil, err
	}
	deniable := r.Deniable || r.HasDecoy
	if err := checkSizes(src, bpc, ch, r, deniable, auth != nil); err != nil {
		return nil, err
	}

	m := toRGBA(src)
	pr := bytes.NewReader(r.Payload)
	switch {
	case r.HasDecoy:
		dl := steg.Layer{Pass: r.DecoyPassword, Payload: r.Decoy}
		hl := steg.Layer{Pass: r.Password, Payload: r.Payload}
		if auth != nil {
			err = steg.EncodeLayersAuth(m, dl, hl, bpc, ch, *auth)
		} else {
			err = steg.EncodeLayers(m, dl, hl, bpc, ch)
		}
	case deniable && auth != nil:
		err = steg.EncodeDeniableAuth(m, r.Password, pr, bpc, ch, *auth)
	case deniable:
		err = steg.EncodeDeniable(m, r.Password, pr, bpc, ch)
	case auth != nil:
		err = steg.EncodeAuth(m, r.Password, pr, bpc, ch, *auth)
	default:
		err = steg.Encode(m, r.Password, pr, bpc, ch)
	}
	if err != nil {
		return nil, err
	}

	var out bytes.Buffer
	if err := png.Encode(&out, m); err != nil {
		return nil, fmt.Errorf("unable to write the PNG: %w", err)
	}
	if err := verify(out.Bytes(), r, auth, bpc, ch); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// verify decodes the written PNG as a recipient would and compares.
func verify(pngBytes []byte, r EncodeRequest, auth *steg.SenderAuth, bpc, ch int) error {
	img, err := decodeImage(pngBytes)
	if err != nil {
		return fmt.Errorf("verification failed: %w", err)
	}
	m := toRGBA(img)
	var got []byte
	index := -1
	if auth != nil {
		got, index, err = steg.DecodeAuth(m, r.Password, bpc, ch, auth)
	} else {
		got, err = steg.Decode(m, r.Password, bpc, ch)
	}
	if err != nil || !bytes.Equal(got, r.Payload) {
		return fmt.Errorf("verification failed: the written image does not decode the payload")
	}
	if auth != nil && index != 0 {
		return errors.New("verification failed: the written image does not carry the sender tag")
	}
	if r.HasDecoy {
		got, err := steg.Decode(m, r.DecoyPassword, bpc, ch)
		if err != nil || !bytes.Equal(got, r.Decoy) {
			return errors.New("verification failed: the written image does not decode the decoy")
		}
	}
	return nil
}

// checkSizes mirrors cmd/steg's checkEncodeSizes, so a payload that cannot fit
// is rejected before Argon2id runs, with the same advice.
func checkSizes(src image.Image, bpc, ch int, r EncodeRequest, deniable, authenticated bool) error {
	full := steg.CapacityBytes(src, bpc, ch)
	grouped := steg.DeniableCapacityBytes(src, bpc, ch)
	tooLarge, tagNote := "message too large", ""
	if authenticated {
		full = steg.AuthCapacityBytes(src, bpc, ch)
		grouped = steg.DeniableAuthCapacityBytes(src, bpc, ch)
		tooLarge = "message too large to sign"
		tagNote = fmt.Sprintf(", with the %d-byte sender tag", steg.AuthTagSize)
	}
	n := len(r.Payload)
	if !deniable {
		if n > full {
			return fmt.Errorf("%s: %d bytes, capacity %d bytes%s", tooLarge, n, max(full, 0), tagNote)
		}
		return nil
	}
	if n > grouped {
		err := fmt.Errorf("%s: %d bytes, capacity %d bytes per layer in deniable mode%s", tooLarge, n, max(grouped, 0), tagNote)
		if !r.HasDecoy && n <= full {
			return fmt.Errorf("%w; it fits without deniable mode (%d bytes), which uses the whole image but leaves no room for a decoy", err, full)
		}
		return err
	}
	if r.HasDecoy {
		if c := steg.DeniableCapacityBytes(src, bpc, ch); len(r.Decoy) > c {
			return fmt.Errorf("decoy too large: %d bytes, capacity %d bytes per layer", len(r.Decoy), max(c, 0))
		}
		if err := steg.CheckLayers(src, len(r.Decoy), n, bpc, ch, authenticated); err != nil {
			return errors.New(strings.TrimPrefix(err.Error(), "steg: "))
		}
	}
	return nil
}

// DecodeRequest is one decode. Image and Password are required.
type DecodeRequest struct {
	Image    []byte
	Password []byte

	// Sender check (CLI --auth-key with --from): the recipient's ssh-ed25519
	// private key, its passphrase if encrypted, and the candidate senders'
	// public keys in authorized_keys form. Set AuthKey and Senders together
	// or neither.
	AuthKey        []byte
	AuthPassphrase []byte
	Senders        []byte

	Settings
}

// DecodeResult is a decoded payload and, with a sender check, its outcome.
type DecodeResult struct {
	Payload []byte
	// Checked is true when a sender check ran. Then Verified says whether a
	// candidate's tag matched, and Fingerprint and Comment name that key.
	// An unverified payload is still returned: the caller decides whether to
	// show it (cmd/steg needs --allow-unverified).
	Checked     bool
	Verified    bool
	Fingerprint string
	Comment     string
}

// Decode extracts the payload. A wrong password, a wrong setting and an image
// with nothing in it all give ErrNothingFound.
func Decode(r DecodeRequest) (DecodeResult, error) {
	bpc, ch, err := r.resolve()
	if err != nil {
		return DecodeResult{}, err
	}
	if len(r.Password) == 0 {
		return DecodeResult{}, errors.New("a password is required")
	}
	var recipient *sshkey.PrivateKey
	var senders []sshkey.PublicKey
	switch {
	case len(r.AuthKey) > 0 && len(r.Senders) > 0:
		if senders, err = parsePublicKeys(r.Senders, "the senders' keys"); err != nil {
			return DecodeResult{}, err
		}
		if recipient, err = parsePrivateKey(r.AuthKey, r.AuthPassphrase); err != nil {
			return DecodeResult{}, err
		}
	case len(r.AuthKey) > 0 || len(r.Senders) > 0:
		return DecodeResult{}, errors.New("checking the sender needs both your SSH private key and the senders' public keys")
	}
	img, err := decodeImage(r.Image)
	if err != nil {
		return DecodeResult{}, err
	}
	m := toRGBA(img)
	if recipient == nil {
		p, err := steg.Decode(m, r.Password, bpc, ch)
		if err != nil {
			return DecodeResult{}, ErrNothingFound
		}
		return DecodeResult{Payload: p}, nil
	}
	cands := make([]*ecdh.PublicKey, len(senders))
	for i, k := range senders {
		cands[i] = k.X25519
	}
	p, index, err := steg.DecodeAuth(m, r.Password, bpc, ch, steg.Senders{Recipient: recipient.X25519, Candidates: cands})
	if err != nil {
		return DecodeResult{}, ErrNothingFound
	}
	res := DecodeResult{Payload: p, Checked: true}
	if index >= 0 {
		res.Verified = true
		res.Fingerprint = senders[index].Fingerprint()
		res.Comment = senders[index].Comment
	}
	return res, nil
}

// senderAuth builds the encode-side key pair, or nil when not authenticating.
func senderAuth(key, passphrase, recipient []byte) (*steg.SenderAuth, error) {
	switch {
	case len(key) == 0 && len(recipient) == 0:
		return nil, nil
	case len(key) == 0 || len(recipient) == 0:
		return nil, errors.New("signing needs both your SSH private key and the recipient's public key")
	}
	keys, err := parsePublicKeys(recipient, "the recipient's key")
	if err != nil {
		return nil, err
	}
	if len(keys) != 1 {
		return nil, fmt.Errorf("the recipient has %d ssh-ed25519 keys; the tag is for one key: keep only the one to use", len(keys))
	}
	sender, err := parsePrivateKey(key, passphrase)
	if err != nil {
		return nil, err
	}
	auth := &steg.SenderAuth{Sender: sender.X25519, Recipient: keys[0].X25519}
	if err := auth.Validate(); err != nil {
		return nil, fmt.Errorf("the recipient's key: %w", err)
	}
	return auth, nil
}

func parsePrivateKey(key, passphrase []byte) (*sshkey.PrivateKey, error) {
	var pp func() ([]byte, error)
	if len(passphrase) > 0 {
		pp = func() ([]byte, error) { return passphrase, nil }
	} else {
		pp = func() ([]byte, error) { return nil, ErrPassphraseNeeded }
	}
	k, err := sshkey.ParsePrivateKey(key, pp)
	if err != nil {
		if errors.Is(err, ErrPassphraseNeeded) {
			return nil, ErrPassphraseNeeded
		}
		return nil, fmt.Errorf("your SSH private key: %w", err)
	}
	return k, nil
}

func parsePublicKeys(data []byte, what string) ([]sshkey.PublicKey, error) {
	keys, skipped, err := sshkey.ParseAuthorizedKeys(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("%s: no ssh-ed25519 key (%d key(s) of other types)", what, skipped)
	}
	return keys, nil
}

func decodeImage(b []byte) (image.Image, error) {
	img, _, err := image.Decode(bytes.NewReader(b))
	if errors.Is(err, image.ErrFormat) {
		return nil, errors.New("this is not a PNG, BMP or TIFF file; JPEG and WebP images cannot carry steg data")
	}
	if err != nil {
		return nil, fmt.Errorf("unable to read the image: %w", err)
	}
	return img, nil
}

func toRGBA(src image.Image) *image.RGBA {
	b := src.Bounds()
	m := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(m, m.Bounds(), src, b.Min, draw.Src)
	return m
}

func isOpaque(img image.Image) bool {
	if o, ok := img.(interface{ Opaque() bool }); ok {
		return o.Opaque()
	}
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a != 0xffff {
				return false
			}
		}
	}
	return true
}
