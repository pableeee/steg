// Package sshkey turns ssh-ed25519 keys into the X25519 keys that steg's
// deniable sender authentication uses (docs/adr-003-deniable-sender-auth.md),
// and reads public keys from authorized_keys-style files and from GitHub.
//
// The conversion is the one age uses for SSH recipients and libsodium for
// crypto_sign_ed25519_*_to_curve25519:
//
//   - private: the X25519 scalar is the first 32 bytes of SHA-512(seed),
//     clamped (RFC 8032 §5.1.5, RFC 7748 §5);
//   - public: the Edwards y coordinate maps to the Montgomery u coordinate,
//     u = (1 + y) / (1 − y) mod 2^255 − 19 (RFC 7748 §4.1).
//
// The public map is computed with math/big. It is not constant-time, which is
// fine: it only ever sees public keys.
package sshkey

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/sha512"
	"errors"
	"fmt"
	"math/big"

	"golang.org/x/crypto/ssh"
)

// PublicKey is an ssh-ed25519 public key with its X25519 form.
type PublicKey struct {
	SSH    ssh.PublicKey
	X25519 *ecdh.PublicKey
	// Comment is the authorized_keys comment, if any.
	Comment string
}

// Fingerprint returns the key's OpenSSH SHA256 fingerprint ("SHA256:…").
func (k PublicKey) Fingerprint() string { return ssh.FingerprintSHA256(k.SSH) }

// PrivateKey is an ssh-ed25519 private key with its X25519 form.
type PrivateKey struct {
	Public PublicKey
	X25519 *ecdh.PrivateKey
}

// ErrNotEd25519 is returned for SSH keys of any other type (RSA, ECDSA, …).
var ErrNotEd25519 = errors.New("only ssh-ed25519 keys can be used for sender authentication")

// ParsePrivateKey parses an OpenSSH (or PKCS#8) ssh-ed25519 private key. If the
// key is encrypted, passphrase is called once to get its passphrase; a nil
// passphrase makes an encrypted key an error.
func ParsePrivateKey(pemBytes []byte, passphrase func() ([]byte, error)) (*PrivateKey, error) {
	raw, err := ssh.ParseRawPrivateKey(pemBytes)
	var missing *ssh.PassphraseMissingError
	if errors.As(err, &missing) {
		if passphrase == nil {
			return nil, fmt.Errorf("the SSH key is encrypted and no passphrase is available")
		}
		pp, perr := passphrase()
		if perr != nil {
			return nil, perr
		}
		raw, err = ssh.ParseRawPrivateKeyWithPassphrase(pemBytes, pp)
	}
	if err != nil {
		return nil, fmt.Errorf("parse SSH private key: %w", err)
	}
	var priv ed25519.PrivateKey
	switch k := raw.(type) {
	case *ed25519.PrivateKey:
		priv = *k
	case ed25519.PrivateKey:
		priv = k
	default:
		return nil, ErrNotEd25519
	}
	return FromEd25519(priv)
}

// FromEd25519 converts an Ed25519 private key to its X25519 form.
func FromEd25519(priv ed25519.PrivateKey) (*PrivateKey, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("invalid Ed25519 private key length %d", len(priv))
	}
	xpriv, err := X25519PrivateKey(priv)
	if err != nil {
		return nil, err
	}
	pub, err := NewPublicKey(priv.Public().(ed25519.PublicKey), "")
	if err != nil {
		return nil, err
	}
	return &PrivateKey{Public: pub, X25519: xpriv}, nil
}

// NewPublicKey wraps an Ed25519 public key with its X25519 form.
func NewPublicKey(pub ed25519.PublicKey, comment string) (PublicKey, error) {
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return PublicKey{}, err
	}
	x, err := X25519PublicKey(pub)
	if err != nil {
		return PublicKey{}, err
	}
	return PublicKey{SSH: sshPub, X25519: x, Comment: comment}, nil
}

// X25519PrivateKey returns the X25519 private key of an Ed25519 private key:
// the clamped first half of SHA-512 of its seed, the scalar Ed25519 itself
// signs with.
func X25519PrivateKey(priv ed25519.PrivateKey) (*ecdh.PrivateKey, error) {
	h := sha512.Sum512(priv.Seed())
	s := h[:32]
	s[0] &= 248
	s[31] &= 127
	s[31] |= 64
	return ecdh.X25519().NewPrivateKey(s)
}

var (
	// p = 2^255 − 19, the field prime of both curve forms.
	fieldP = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 255), big.NewInt(19))
	// edD = −121665 / 121666 mod p, the Edwards curve constant.
	edD = func() *big.Int {
		num := new(big.Int).Neg(big.NewInt(121665))
		den := new(big.Int).ModInverse(big.NewInt(121666), fieldP)
		d := num.Mul(num, den)
		return d.Mod(d, fieldP)
	}()
	bigOne = big.NewInt(1)
)

// X25519PublicKey returns the X25519 public key of an Ed25519 public key,
// u = (1 + y) / (1 − y) mod p. It rejects encodings that are not points on the
// Edwards curve and the identity (y = 1), whose u would divide by zero.
// Low-order points that do map are left to crypto/ecdh, whose ECDH rejects
// them.
func X25519PublicKey(pub ed25519.PublicKey) (*ecdh.PublicKey, error) {
	if len(pub) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("invalid Ed25519 public key length %d", len(pub))
	}
	// The encoding is y in little-endian with the sign of x in the top bit.
	le := make([]byte, 32)
	copy(le, pub)
	le[31] &= 0x7f
	y := new(big.Int).SetBytes(reverse(le))
	if y.Cmp(fieldP) >= 0 {
		return nil, errors.New("invalid Ed25519 public key: y is not reduced")
	}
	if !onCurve(y) {
		return nil, errors.New("invalid Ed25519 public key: not a point on the curve")
	}
	den := new(big.Int).Sub(bigOne, y)
	den.Mod(den, fieldP)
	if den.Sign() == 0 {
		return nil, errors.New("invalid Ed25519 public key: identity point")
	}
	u := new(big.Int).Add(bigOne, y)
	u.Mul(u, new(big.Int).ModInverse(den, fieldP))
	u.Mod(u, fieldP)

	out := make([]byte, 32)
	u.FillBytes(out)
	return ecdh.X25519().NewPublicKey(reverse(out))
}

// onCurve reports whether some x satisfies −x² + y² = 1 + d·x²·y², i.e.
// whether x² = (y² − 1) / (d·y² + 1) is a square mod p (Euler's criterion).
func onCurve(y *big.Int) bool {
	y2 := new(big.Int).Mul(y, y)
	y2.Mod(y2, fieldP)
	num := new(big.Int).Sub(y2, bigOne)
	num.Mod(num, fieldP)
	den := new(big.Int).Mul(edD, y2)
	den.Add(den, bigOne)
	den.Mod(den, fieldP)
	if den.Sign() == 0 {
		return false
	}
	x2 := num.Mul(num, new(big.Int).ModInverse(den, fieldP))
	x2.Mod(x2, fieldP)
	if x2.Sign() == 0 {
		return true
	}
	exp := new(big.Int).Rsh(new(big.Int).Sub(fieldP, bigOne), 1)
	return new(big.Int).Exp(x2, exp, fieldP).Cmp(bigOne) == 0
}

func reverse(b []byte) []byte {
	out := make([]byte, len(b))
	for i := range b {
		out[i] = b[len(b)-1-i]
	}
	return out
}
