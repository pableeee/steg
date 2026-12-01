package steg

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/hex"
	"testing"
)

// TestAuthTagVector pins the tag computation. The expected value was computed
// with an independent implementation (Python's hmac/hashlib, HKDF-Extract and
// HKDF-Expand written out by hand per RFC 5869):
//
//	prk = HMAC-SHA256(salt, ss); okm = HMAC-SHA256(prk, info ‖ 0x01)
//	tag = HMAC-SHA256(okm, payload)[:16]
func TestAuthTagVector(t *testing.T) {
	ss := make([]byte, 32)
	for i := range ss {
		ss[i] = byte(i)
	}
	salt := make([]byte, 16)
	for i := range salt {
		salt[i] = byte(100 + i)
	}
	spub := bytes.Repeat([]byte{0xaa}, 32)
	rpub := bytes.Repeat([]byte{0xbb}, 32)
	tag, err := authTag(ss, salt, spub, rpub, []byte("attack at dawn"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := hex.EncodeToString(tag), "95c786b38be864eefaf48324e56d39dd"; got != want {
		t.Fatalf("tag %s, want %s", got, want)
	}
}

// A tag that differs in any bit does not verify; checkAuth only reads the
// AuthTagSize bytes after the payload.
func TestCheckAuthRejectsTamperedTag(t *testing.T) {
	s, r := testAuthKeys(t)
	auth := &SenderAuth{Sender: s, Recipient: r.PublicKey()}
	payload := []byte("hello")
	salt := bytes.Repeat([]byte{7}, saltBytes)
	padded := make([]byte, 64)
	padded[0] = byte(len(payload))
	copy(padded[4:], payload)
	if err := auth.fillTag(padded, len(payload), salt); err != nil {
		t.Fatal(err)
	}
	v := Senders{Recipient: r, Candidates: []*ecdhPub{s.PublicKey()}}
	if _, i, _ := checkAuth(padded, salt, v); i != 0 {
		t.Fatalf("untampered: index %d", i)
	}
	for bit := 0; bit < AuthTagSize*8; bit += 13 {
		c := append([]byte(nil), padded...)
		c[4+len(payload)+bit/8] ^= 1 << (bit % 8)
		if _, i, _ := checkAuth(c, salt, v); i != -1 {
			t.Fatalf("tag bit %d flipped: verified as %d", bit, i)
		}
	}
	// A different salt (another image) gives a different key.
	if _, i, _ := checkAuth(padded, bytes.Repeat([]byte{8}, saltBytes), v); i != -1 {
		t.Fatal("tag verified under another salt")
	}
	// A block with less than AuthTagSize bytes after the payload has no tag.
	if _, i, _ := checkAuth(padded[:4+len(payload)+AuthTagSize-1], salt, v); i != -1 {
		t.Fatal("truncated block verified")
	}
}

type ecdhPub = ecdh.PublicKey

// testAuthKeys returns two fresh X25519 key pairs (sender, recipient).
func testAuthKeys(t *testing.T) (*ecdh.PrivateKey, *ecdh.PrivateKey) {
	t.Helper()
	s, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	r, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return s, r
}
