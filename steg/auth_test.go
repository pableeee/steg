package steg_test

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"image/draw"
	"io"
	"strings"
	"testing"

	"github.com/pableeee/steg/steg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func x25519Key(t *testing.T) *ecdh.PrivateKey {
	t.Helper()
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	require.NoError(t, err)
	return k
}

type encodeAuthFn func(draw.Image, []byte, io.Reader, int, int, steg.SenderAuth) error
type decodeAuthFn func(draw.Image, []byte, int, int, steg.Verifier) ([]byte, int, error)

var authPaths = []struct {
	name string
	enc  encodeAuthFn
	dec  decodeAuthFn
}{
	{"sequential", steg.EncodeAuth, steg.DecodeAuth},
	{"parallel", steg.EncodeAuthParallel, steg.DecodeAuthParallel},
	{"seq-enc/par-dec", steg.EncodeAuth, steg.DecodeAuthParallel},
}

func TestAuthRoundTrip(t *testing.T) {
	sender, recipient, other := x25519Key(t), x25519Key(t), x25519Key(t)
	auth := steg.SenderAuth{Sender: sender, Recipient: recipient.PublicKey()}
	for _, p := range authPaths {
		for _, size := range []int{0, 10, 44, 45, 1000} {
			m := noisyImage(128, 128, int64(size+1))
			payload := bytes.Repeat([]byte("x"), size)
			require.NoError(t, p.enc(m, []byte("pw"), bytes.NewReader(payload), 1, 3, auth), "%s %d", p.name, size)

			// The recipient finds the sender among several candidates.
			got, i, err := p.dec(m, []byte("pw"), 1, 3, steg.Senders{
				Recipient:  recipient,
				Candidates: []*ecdh.PublicKey{other.PublicKey(), sender.PublicKey()},
			})
			require.NoError(t, err)
			assert.Equal(t, payload, got)
			assert.Equal(t, 1, i, "%s %d: sender index", p.name, size)

			// The sender can check its own tag.
			_, i, err = p.dec(m, []byte("pw"), 1, 3, &auth)
			require.NoError(t, err)
			assert.Equal(t, 0, i)

			// Plain decoders still read the payload: no format change.
			got, err = steg.Decode(m, []byte("pw"), 1, 3)
			require.NoError(t, err)
			assert.Equal(t, payload, got)
		}
	}
}

func TestAuthRejectsWrongSenderAndUnauthenticated(t *testing.T) {
	sender, recipient, other := x25519Key(t), x25519Key(t), x25519Key(t)
	verify := steg.Senders{Recipient: recipient, Candidates: []*ecdh.PublicKey{sender.PublicKey()}}

	// An image written without authentication: payload returned, no match.
	m := noisyImage(64, 64, 1)
	require.NoError(t, steg.Encode(m, []byte("pw"), strings.NewReader("plain"), 1, 3))
	got, i, err := steg.DecodeAuth(m, []byte("pw"), 1, 3, verify)
	require.NoError(t, err)
	assert.Equal(t, []byte("plain"), got)
	assert.Equal(t, -1, i)

	// Written by another sender.
	m = noisyImage(64, 64, 2)
	require.NoError(t, steg.EncodeAuth(m, []byte("pw"), strings.NewReader("hi"), 1, 3,
		steg.SenderAuth{Sender: other, Recipient: recipient.PublicKey()}))
	_, i, err = steg.DecodeAuth(m, []byte("pw"), 1, 3, verify)
	require.NoError(t, err)
	assert.Equal(t, -1, i)

	// For another recipient.
	m = noisyImage(64, 64, 3)
	require.NoError(t, steg.EncodeAuth(m, []byte("pw"), strings.NewReader("hi"), 1, 3,
		steg.SenderAuth{Sender: sender, Recipient: other.PublicKey()}))
	_, i, err = steg.DecodeAuth(m, []byte("pw"), 1, 3, verify)
	require.NoError(t, err)
	assert.Equal(t, -1, i)

	// Wrong password is still a decode error, as for Decode.
	_, _, err = steg.DecodeAuth(m, []byte("nope"), 1, 3, verify)
	assert.Error(t, err)
}

// A payload from S to R must not verify as one from R to S, although both
// share the same Diffie-Hellman secret.
func TestAuthReflection(t *testing.T) {
	s, r := x25519Key(t), x25519Key(t)
	m := noisyImage(64, 64, 4)
	require.NoError(t, steg.EncodeAuth(m, []byte("pw"), strings.NewReader("hi"), 1, 3,
		steg.SenderAuth{Sender: s, Recipient: r.PublicKey()}))
	_, i, err := steg.DecodeAuth(m, []byte("pw"), 1, 3,
		steg.Senders{Recipient: s, Candidates: []*ecdh.PublicKey{r.PublicKey()}})
	require.NoError(t, err)
	assert.Equal(t, -1, i, "S→R verified as R→S")
}

func TestAuthCapacity(t *testing.T) {
	s, r := x25519Key(t), x25519Key(t)
	auth := steg.SenderAuth{Sender: s, Recipient: r.PublicKey()}
	m := noisyImage(32, 32, 5)
	capAuth := steg.AuthCapacityBytes(m, 1, 3)
	require.Equal(t, steg.CapacityBytes(m, 1, 3)-steg.AuthTagSize, capAuth)

	// Exactly at the authenticated capacity: fits and verifies.
	payload := bytes.Repeat([]byte{1}, capAuth)
	require.NoError(t, steg.EncodeAuth(m, []byte("pw"), bytes.NewReader(payload), 1, 3, auth))
	got, i, err := steg.DecodeAuth(m, []byte("pw"), 1, 3,
		steg.Senders{Recipient: r, Candidates: []*ecdh.PublicKey{s.PublicKey()}})
	require.NoError(t, err)
	assert.Equal(t, payload, got)
	assert.Equal(t, 0, i)

	// One byte more fits without authentication but not with it.
	m = noisyImage(32, 32, 6)
	before := append([]byte(nil), m.Pix...)
	err = steg.EncodeAuth(m, []byte("pw"), bytes.NewReader(make([]byte, capAuth+1)), 1, 3, auth)
	assert.ErrorContains(t, err, "too large to authenticate")
	assert.Equal(t, before, m.Pix, "carrier modified")
}

func TestAuthRejectsMissingKeys(t *testing.T) {
	m := noisyImage(32, 32, 7)
	err := steg.EncodeAuth(m, []byte("pw"), strings.NewReader("x"), 1, 3, steg.SenderAuth{})
	assert.Error(t, err)
	_, _, err = steg.DecodeAuth(m, []byte("pw"), 1, 3, nil)
	assert.Error(t, err)
}

// A low-order recipient key gives an all-zero shared secret. EncodeAuth must
// reject it before writing anything, including the salt.
func TestAuthRejectsLowOrderRecipient(t *testing.T) {
	m := noisyImage(32, 32, 8)
	before := append([]byte(nil), m.Pix...)
	zero, err := ecdh.X25519().NewPublicKey(make([]byte, 32))
	require.NoError(t, err)
	auth := steg.SenderAuth{Sender: x25519Key(t), Recipient: zero}
	assert.Error(t, auth.Validate())
	err = steg.EncodeAuth(m, []byte("pw"), strings.NewReader("x"), 1, 3, auth)
	assert.Error(t, err)
	assert.Equal(t, before, m.Pix, "carrier modified by a rejected encode")
}

// A typed-nil *SenderAuth verifier reports "not authenticated" instead of
// panicking.
func TestAuthNilSenderAuthVerifier(t *testing.T) {
	m := noisyImage(64, 64, 9)
	auth := steg.SenderAuth{Sender: x25519Key(t), Recipient: x25519Key(t).PublicKey()}
	require.NoError(t, steg.EncodeAuth(m, []byte("pw"), strings.NewReader("hi"), 1, 3, auth))
	var v *steg.SenderAuth
	got, idx, err := steg.DecodeAuth(m, []byte("pw"), 1, 3, v)
	require.NoError(t, err)
	assert.Equal(t, []byte("hi"), got)
	assert.Equal(t, -1, idx)
}
