package sshkey

import (
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// conversionVectors pin the Ed25519 → X25519 public key map. The expected u
// coordinates were computed independently with filippo.io/edwards25519
// (Point.SetBytes(pub).BytesMontgomery(), the conversion age uses for SSH
// recipients), in a scratch module outside this repository so that steg does
// not depend on it. Seeds are SHA-256("steg sshkey vector " + i).
var conversionVectors = []struct{ seed, edPub, x25519Pub string }{
	{"10aeb70c3e42c13305da700d015cc0ce6415fda8a590b3cf78465ec7a5bcd48d",
		"bb03f9747a711e39df289f83e8799f49802ad1b974c9f2a649402c584154fea3",
		"ac310346d112909259477211b475eaa6566d3c237f24f7665231a35647380d3f"},
	{"c541d35a23875e96cce673a5dabc501be371c69e48f7a94ac00992a1f1c75ef4",
		"6f4722514ab56752e362333dd7d0a3f773c73eb22586dc042ee5239997651d4b",
		"95a5f8d612a5620b5a369758d4b89fe306c809eab1e68a8df2e631fb3e67da1d"},
	{"e6392e1b29cffb8cdd58a46ffef414878e846c456e71a2c445da03ed3ad27560",
		"6c2ae00f84260d780611618d1aecb5856a84f8bfb8174fd80a306b3004d7a8a7",
		"6f58682b50a63c52cbdedd30d7d471988397413e97f15d5a0bdd6888b76db920"},
	{"55a9ca6a4e1ad04ed47ae256f73c5a2b5dbce1d6a5f78ad152ac40f645142149",
		"cb5867a512a048279a4c7d8fa88f717aa4b10319bb7bf5d0356c3cb0e661ffbf",
		"76b2f97e2f8039c9bdacb409f9060f5cf6ce2d8d927fbabc29299c181c93730d"},
}

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestConversionVectors(t *testing.T) {
	for i, v := range conversionVectors {
		seed := sha256.Sum256([]byte(fmt.Sprintf("steg sshkey vector %d", i)))
		if hex.EncodeToString(seed[:]) != v.seed {
			t.Fatalf("vector %d: seed derivation changed", i)
		}
		priv := ed25519.NewKeyFromSeed(seed[:])
		if got := hex.EncodeToString(priv.Public().(ed25519.PublicKey)); got != v.edPub {
			t.Fatalf("vector %d: Ed25519 public key %s, want %s", i, got, v.edPub)
		}
		x, err := X25519PublicKey(unhex(t, v.edPub))
		if err != nil {
			t.Fatal(err)
		}
		if got := hex.EncodeToString(x.Bytes()); got != v.x25519Pub {
			t.Errorf("vector %d: X25519 public key %s, want %s", i, got, v.x25519Pub)
		}
	}
}

// The two halves of the conversion are computed in unrelated ways (a hash of
// the seed vs a field map of the public point); they must agree, for any key.
func TestPrivateAndPublicConversionAgree(t *testing.T) {
	for range 200 {
		edPub, edPriv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		xpriv, err := X25519PrivateKey(edPriv)
		if err != nil {
			t.Fatal(err)
		}
		xpub, err := X25519PublicKey(edPub)
		if err != nil {
			t.Fatal(err)
		}
		if !xpriv.PublicKey().Equal(xpub) {
			t.Fatalf("X25519(converted private) != converted public for %x", edPub)
		}
	}
}

func TestX25519PublicKeyRejectsInvalid(t *testing.T) {
	identity := make([]byte, 32)
	identity[0] = 1 // y = 1
	notOnCurve := make([]byte, 32)
	notOnCurve[0] = 2 // y = 2: (y²−1)/(d·y²+1) is not a square mod p
	unreduced := make([]byte, 32)
	for i := range unreduced {
		unreduced[i] = 0xff
	}
	unreduced[31] = 0x7f // y = 2^255 − 1 ≥ p
	for name, pub := range map[string][]byte{
		"identity": identity, "not on curve": notOnCurve, "unreduced": unreduced, "short": make([]byte, 31),
	} {
		if _, err := X25519PublicKey(pub); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func marshalPrivate(t *testing.T, priv any, passphrase string) []byte {
	t.Helper()
	var block *pem.Block
	var err error
	if passphrase == "" {
		block, err = ssh.MarshalPrivateKey(priv, "test key")
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, "test key", []byte(passphrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(block)
}

func TestParsePrivateKey(t *testing.T) {
	edPub, edPriv, _ := ed25519.GenerateKey(rand.Reader)
	want, err := X25519PublicKey(edPub)
	if err != nil {
		t.Fatal(err)
	}

	k, err := ParsePrivateKey(marshalPrivate(t, edPriv, ""), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !k.X25519.PublicKey().Equal(want) || !k.Public.X25519.Equal(want) {
		t.Fatal("plain key: wrong X25519 key")
	}

	enc := marshalPrivate(t, edPriv, "hunter2")
	if _, err := ParsePrivateKey(enc, nil); err == nil {
		t.Fatal("encrypted key accepted without a passphrase")
	}
	calls := 0
	k, err = ParsePrivateKey(enc, func() ([]byte, error) { calls++; return []byte("hunter2"), nil })
	if err != nil || calls != 1 || !k.X25519.PublicKey().Equal(want) {
		t.Fatalf("encrypted key: err %v, %d passphrase calls", err, calls)
	}
	if _, err := ParsePrivateKey(enc, func() ([]byte, error) { return []byte("wrong"), nil }); err == nil {
		t.Fatal("wrong passphrase accepted")
	}

	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParsePrivateKey(marshalPrivate(t, rsaKey, ""), nil); !errors.Is(err, ErrNotEd25519) {
		t.Fatalf("RSA key: got %v, want ErrNotEd25519", err)
	}
}

func authorizedLine(t *testing.T, pub any, comment string) string {
	t.Helper()
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp)))
	if comment != "" {
		line += " " + comment
	}
	return line
}

func TestParseAuthorizedKeys(t *testing.T) {
	ed1, _, _ := ed25519.GenerateKey(rand.Reader)
	ed2, _, _ := ed25519.GenerateKey(rand.Reader)
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	data := strings.Join([]string{
		"# my keys",
		authorizedLine(t, ed1, "laptop"),
		"",
		authorizedLine(t, &rsaKey.PublicKey, "old"),
		authorizedLine(t, ed2, ""),
	}, "\n")
	keys, skipped, err := ParseAuthorizedKeys([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || skipped != 1 || keys[0].Comment != "laptop" {
		t.Fatalf("got %d keys, %d skipped, comment %q", len(keys), skipped, keys[0].Comment)
	}
	if !strings.HasPrefix(keys[0].Fingerprint(), "SHA256:") {
		t.Fatalf("fingerprint %q", keys[0].Fingerprint())
	}
	if _, _, err := ParseAuthorizedKeys([]byte("ssh-ed25519 not-base64!!\n")); err == nil {
		t.Fatal("malformed line accepted")
	}

	// A comment after the last key is not an error.
	keys, _, err = ParseAuthorizedKeys([]byte(authorizedLine(t, ed1, "") + "\n# end of file\n\n"))
	if err != nil || len(keys) != 1 {
		t.Fatalf("trailing comment: %d keys, err %v", len(keys), err)
	}
	// A malformed line between valid ones is an error, not silently skipped.
	_, _, err = ParseAuthorizedKeys([]byte(authorizedLine(t, ed1, "") + "\ngarbage\n" + authorizedLine(t, ed2, "")))
	if err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("malformed middle line: err %v", err)
	}
}

func TestFetchGitHubKeys(t *testing.T) {
	ed1, _, _ := ed25519.GenerateKey(rand.Reader)
	ed2, _, _ := ed25519.GenerateKey(rand.Reader)
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	users := map[string]string{
		"two-ed":   authorizedLine(t, ed1, "") + "\n" + authorizedLine(t, ed2, "") + "\n",
		"rsa-only": authorizedLine(t, &rsaKey.PublicKey, "") + "\n",
		"mixed":    authorizedLine(t, &rsaKey.PublicKey, "") + "\n" + authorizedLine(t, ed1, "") + "\n",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := users[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), ".keys")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	ctx := context.Background()

	keys, err := FetchGitHubKeys(ctx, srv.Client(), srv.URL, "two-ed")
	if err != nil || len(keys) != 2 || keys[0].Comment != "github.com/two-ed" {
		t.Fatalf("two-ed: %d keys, err %v", len(keys), err)
	}
	keys, err = FetchGitHubKeys(ctx, srv.Client(), srv.URL, "mixed")
	if err != nil || len(keys) != 1 {
		t.Fatalf("mixed: %d keys, err %v", len(keys), err)
	}
	if _, err := FetchGitHubKeys(ctx, srv.Client(), srv.URL, "rsa-only"); err == nil ||
		!strings.Contains(err.Error(), "no ssh-ed25519 key (1 key(s) of other types)") {
		t.Fatalf("rsa-only: got %v", err)
	}
	if _, err := FetchGitHubKeys(ctx, srv.Client(), srv.URL, "nobody"); err == nil {
		t.Fatal("404 accepted")
	}
	for _, bad := range []string{"", "a/b", "../etc", "-x", "x-", "a--b", strings.Repeat("a", 40)} {
		if _, err := FetchGitHubKeys(ctx, srv.Client(), srv.URL, bad); err == nil ||
			!strings.Contains(err.Error(), "invalid GitHub username") {
			t.Errorf("username %q: got %v", bad, err)
		}
	}
}

// The X25519 keys from the conversion work with crypto/ecdh end to end.
func TestConvertedKeysAgreeOnSharedSecret(t *testing.T) {
	_, aPriv, _ := ed25519.GenerateKey(rand.Reader)
	_, bPriv, _ := ed25519.GenerateKey(rand.Reader)
	a, _ := FromEd25519(aPriv)
	b, _ := FromEd25519(bPriv)
	s1, err := a.X25519.ECDH(b.Public.X25519)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := b.X25519.ECDH(a.Public.X25519)
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(s1) != hex.EncodeToString(s2) {
		t.Fatal("shared secrets differ")
	}
	var _ *ecdh.PublicKey = a.Public.X25519
}
