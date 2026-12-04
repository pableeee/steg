package steg

import (
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"io"
)

// Deniable sender authentication (docs/adr-003-deniable-sender-auth.md).
//
// The sender and the recipient each hold an X25519 key pair. Both can compute
// the same shared secret, ss = X25519(senderPriv, recipientPub) =
// X25519(recipientPriv, senderPub), and from it and the image salt a key that
// authenticates the payload:
//
//	authKey = HKDF-SHA256(ss, salt, authInfo ‖ senderPub ‖ recipientPub)
//	tag     = HMAC-SHA256(authKey, payload)[:AuthTagSize]
//
// The tag is stored in the first AuthTagSize bytes of the padding, right after
// the payload, inside the encrypted and HMAC-protected block:
//
//	[4 B real length][payload][tag][random padding]
//
// The on-image format does not change: a decoder that does not look for a tag
// reads those bytes as padding, and without the right keys they are
// indistinguishable from padding, so not even the password holder can tell
// whether a payload carries a tag. A tag convinces the recipient and nobody
// else, because the recipient could have computed it too.

// AuthTagSize is the length of the sender tag, in bytes. 128-bit tags are the
// usual size for a MAC. Every padded block is sized with room for one, tagged
// or not (paddedSize), so payloads of up to MinPaddedBlock-4-AuthTagSize = 44
// bytes stay in the smallest bucket.
const AuthTagSize = 16

// authInfo is the HKDF domain separator. The sender and recipient public keys
// follow it in that order, so a tag from S to R does not verify as one from R
// to S.
const authInfo = "github.com/pableeee/steg sender auth v1"

// SenderAuth is the sender side of an authenticated encode: the sender's
// X25519 private key and the recipient's X25519 public key. It also implements
// Verifier, so a sender can check that an image it wrote carries its tag.
type SenderAuth struct {
	Sender    *ecdh.PrivateKey
	Recipient *ecdh.PublicKey
}

// Senders is the recipient side of an authenticated decode: the recipient's
// X25519 private key and the public keys of the senders to try. It implements
// Verifier; the index DecodeAuth returns is into Candidates.
type Senders struct {
	Recipient  *ecdh.PrivateKey
	Candidates []*ecdh.PublicKey
}

// Verifier checks the sender tag of a decoded payload. *SenderAuth and Senders
// implement it.
type Verifier interface {
	// match returns the index of the key the tag verifies under, or -1.
	match(payload, tag, salt []byte) int
}

var errAuthKeys = errors.New("steg: sender authentication needs X25519 sender and recipient keys")

// EncodeDeniableAuth is EncodeDeniable (grouped layout) with a sender tag.
// The payload may be up to DeniableAuthCapacityBytes long.
func EncodeDeniableAuth(m draw.Image, pass []byte, r io.Reader, bitsPerChannel, channels int, auth SenderAuth) error {
	payload, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return encodeGrouped(m, []Layer{{Pass: pass, Payload: payload}}, bitsPerChannel, channels, false, &auth)
}

// EncodeDeniableAuthParallel is EncodeDeniableAuth on the parallel path (see
// EncodeDeniableParallel).
func EncodeDeniableAuthParallel(m draw.Image, pass []byte, r io.Reader, bitsPerChannel, channels int, auth SenderAuth) error {
	payload, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return encodeGrouped(m, []Layer{{Pass: pass, Payload: payload}}, bitsPerChannel, channels, true, &auth)
}

// EncodeAuth is Encode with a sender tag: the recipient of auth can check
// with DecodeAuth that auth.Sender wrote the payload. The payload may be up to
// AuthCapacityBytes long.
func EncodeAuth(m draw.Image, pass []byte, r io.Reader, bitsPerChannel, channels int, auth SenderAuth) error {
	return encodeFull(m, pass, r, bitsPerChannel, channels, false, &auth)
}

// EncodeAuthParallel is EncodeAuth on the parallel path.
func EncodeAuthParallel(m draw.Image, pass []byte, r io.Reader, bitsPerChannel, channels int, auth SenderAuth) error {
	return encodeFull(m, pass, r, bitsPerChannel, channels, true, &auth)
}

// EncodeLayersAuth is EncodeLayers with a sender tag on the hidden layer only;
// the decoy is not authenticated. The hidden payload may be up to
// DeniableAuthCapacityBytes long, the decoy up to DeniableCapacityBytes.
func EncodeLayersAuth(m draw.Image, decoy, hidden Layer, bitsPerChannel, channels int, auth SenderAuth) error {
	return encodeGrouped(m, []Layer{decoy, hidden}, bitsPerChannel, channels, false, &auth)
}

// EncodeLayersAuthParallel is EncodeLayersAuth on the parallel path.
func EncodeLayersAuthParallel(m draw.Image, decoy, hidden Layer, bitsPerChannel, channels int, auth SenderAuth) error {
	return encodeGrouped(m, []Layer{decoy, hidden}, bitsPerChannel, channels, true, &auth)
}

// DecodeAuth is Decode that also checks the sender tag with v. It returns the
// payload and the index of the key the tag verifies under (for Senders, an
// index into Candidates; for *SenderAuth, 0), or -1 when no key matches: the
// image was not authenticated, or not by any of these keys. The two cases are
// indistinguishable by design. A -1 is not an error; the caller decides
// whether to use an unverified payload. The tag check costs no Argon2id call.
func DecodeAuth(m draw.Image, pass []byte, bitsPerChannel, channels int, v Verifier) ([]byte, int, error) {
	if v == nil {
		return nil, -1, errAuthKeys
	}
	padded, salt, err := decodePadded(m, pass, bitsPerChannel, channels, readStream)
	if err != nil {
		return nil, -1, err
	}
	return checkAuth(padded, salt[:], v)
}

// DecodeAuthParallel is DecodeAuth on the parallel path (see DecodeParallel).
func DecodeAuthParallel(m draw.Image, pass []byte, bitsPerChannel, channels int, v Verifier) ([]byte, int, error) {
	if v == nil {
		return nil, -1, errAuthKeys
	}
	padded, salt, err := decodePadded(m, pass, bitsPerChannel, channels, readStreamParallel)
	if err != nil {
		return nil, -1, err
	}
	return checkAuth(padded, salt[:], v)
}

// DeniableAuthCapacityBytes is DeniableCapacityBytes for EncodeDeniableAuth
// (and the hidden layer of EncodeLayersAuth): the capacity minus the sender
// tag, or 0.
func DeniableAuthCapacityBytes(m image.Image, bitsPerChannel, channels int) int {
	return max(DeniableCapacityBytes(m, bitsPerChannel, channels)-AuthTagSize, 0)
}

// AuthCapacityBytes is CapacityBytes for EncodeAuth: the capacity
// minus the sender tag, or 0.
func AuthCapacityBytes(m image.Image, bitsPerChannel, channels int) int {
	return max(CapacityBytes(m, bitsPerChannel, channels)-AuthTagSize, 0)
}

// checkAuth splits the authenticated padded block into the payload and the
// candidate tag after it, and asks v which key, if any, the tag verifies
// under. A block with fewer than AuthTagSize bytes after the payload cannot
// carry a tag.
func checkAuth(padded, salt []byte, v Verifier) ([]byte, int, error) {
	payload, err := extractRealPayload(padded)
	if err != nil {
		return nil, -1, err
	}
	rest := padded[4+len(payload):]
	if len(rest) < AuthTagSize {
		return payload, -1, nil
	}
	return payload, v.match(payload, rest[:AuthTagSize], salt), nil
}

// authTag computes the sender tag of payload for the shared secret ss, the
// image salt and the two public keys, sender first.
func authTag(ss, salt, senderPub, recipientPub, payload []byte) ([]byte, error) {
	info := make([]byte, 0, len(authInfo)+len(senderPub)+len(recipientPub))
	info = append(info, authInfo...)
	info = append(info, senderPub...)
	info = append(info, recipientPub...)
	key, err := hkdf.Key(sha256.New, ss, salt, string(info), sha256.Size)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	return mac.Sum(nil)[:AuthTagSize], nil
}

// check validates a non-nil a. A nil a (no authentication) is valid. It also
// runs the key agreement once, so a low-order recipient key (whose shared
// secret would be all zeros) is rejected before the encoder touches a pixel.
func (a *SenderAuth) check() error {
	if a == nil {
		return nil
	}
	return a.Validate()
}

// Validate reports whether a can authenticate an encode: both keys are X25519
// and the recipient key is not a low-order point.
func (a SenderAuth) Validate() error {
	if a.Sender == nil || a.Recipient == nil ||
		a.Sender.Curve() != ecdh.X25519() || a.Recipient.Curve() != ecdh.X25519() {
		return errAuthKeys
	}
	if _, err := a.Sender.ECDH(a.Recipient); err != nil {
		return fmt.Errorf("steg: sender authentication: recipient key: %w", err)
	}
	return nil
}

// reserve is the number of padding bytes the encoder must keep free for the
// tag: AuthTagSize, or 0 without authentication.
func (a *SenderAuth) reserve() int {
	if a == nil {
		return 0
	}
	return AuthTagSize
}

// fillTag writes the sender tag over the reserved padding bytes right after
// the realLen-byte payload in padded. It does nothing when a is nil.
func (a *SenderAuth) fillTag(padded []byte, realLen int, salt []byte) error {
	if a == nil {
		return nil
	}
	tag, err := a.tag(padded[4:4+realLen], salt)
	if err != nil {
		return err
	}
	copy(padded[4+realLen:], tag)
	return nil
}

func (a *SenderAuth) tag(payload, salt []byte) ([]byte, error) {
	ss, err := a.Sender.ECDH(a.Recipient)
	if err != nil {
		return nil, fmt.Errorf("steg: sender authentication: %w", err)
	}
	return authTag(ss, salt, a.Sender.PublicKey().Bytes(), a.Recipient.Bytes(), payload)
}

func (a *SenderAuth) match(payload, tag, salt []byte) int {
	if a == nil || a.Validate() != nil {
		return -1
	}
	want, err := a.tag(payload, salt)
	if err != nil || !hmac.Equal(want, tag) {
		return -1
	}
	return 0
}

func (s Senders) match(payload, tag, salt []byte) int {
	if s.Recipient == nil || s.Recipient.Curve() != ecdh.X25519() {
		return -1
	}
	recipientPub := s.Recipient.PublicKey().Bytes()
	for i, c := range s.Candidates {
		if c == nil || c.Curve() != ecdh.X25519() {
			continue
		}
		// A low-order candidate key makes ECDH fail; it cannot be a sender.
		ss, err := s.Recipient.ECDH(c)
		if err != nil {
			continue
		}
		want, err := authTag(ss, salt, c.Bytes(), recipientPub, payload)
		if err == nil && hmac.Equal(want, tag) {
			return i
		}
	}
	return -1
}
