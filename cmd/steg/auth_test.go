package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// sshIdentity is a throwaway ssh-ed25519 key pair written to a test directory.
type sshIdentity struct {
	privPath, pubPath, pubLine string
}

func newIdentity(t *testing.T, dir, name, passphrase string) sshIdentity {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var block *pem.Block
	if passphrase == "" {
		block, err = ssh.MarshalPrivateKey(priv, name)
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, name, []byte(passphrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	id := sshIdentity{
		privPath: filepath.Join(dir, name),
		pubPath:  filepath.Join(dir, name+".pub"),
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	id.pubLine = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))) + " " + name
	if err := os.WriteFile(id.privPath, pem.EncodeToMemory(block), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(id.pubPath, []byte(id.pubLine+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	return id
}

// authFixture is a carrier, a payload and three identities: alice sends to
// bob, mallory is someone else.
type authFixture struct {
	dir, carrier, msg, out string
	payload                []byte
	alice, bob, mallory    sshIdentity
}

func newAuthFixture(t *testing.T) authFixture {
	t.Helper()
	t.Setenv("STEG_PASSWORD", "")
	t.Setenv("STEG_SSH_PASSPHRASE", "")
	dir := t.TempDir()
	f := authFixture{dir: dir, carrier: filepath.Join(dir, "carrier.png"), out: filepath.Join(dir, "out.png")}
	writeCarrier(t, f.carrier, noisyNRGBA(96, 96, 7))
	f.msg, f.payload = writePayload(t, dir, 300, 8)
	f.alice = newIdentity(t, dir, "alice", "")
	f.bob = newIdentity(t, dir, "bob", "")
	f.mallory = newIdentity(t, dir, "mallory", "")
	return f
}

// encodeAuth runs `steg encode` with the given authentication flags.
func (f authFixture) encodeAuth(t *testing.T, par bool, set func()) error {
	t.Helper()
	setGlobals(t, par, 1, 3)
	encoderFlags.inputImage, encoderFlags.inputMessage, encoderFlags.outputImage = f.carrier, f.msg, f.out
	encoderFlags.key = testPass
	// The flags are globals: clear the authentication ones a previous call set.
	encoderFlags.authKey, encoderFlags.to, encoderFlags.toGithub = "", "", ""
	encoderFlags.deniable, encoderFlags.decoyInput, encoderFlags.decoyKey = false, "", ""
	set()
	return runEncode()
}

// decodeAuth runs `steg decode` on f.out with the given authentication flags
// and returns the decoded file's contents, or the error.
func (f authFixture) decodeAuth(t *testing.T, par bool, set func()) ([]byte, string, error) {
	t.Helper()
	setGlobals(t, par, 1, 3)
	out := filepath.Join(t.TempDir(), "decoded.bin")
	decoderFlags.inputFile, decoderFlags.outputFile, decoderFlags.key = f.out, out, testPass
	decoderFlags.authKey, decoderFlags.from, decoderFlags.fromGithub = "", "", ""
	decoderFlags.allowUnverified = false
	set()
	if err := runDecode(); err != nil {
		return nil, out, err
	}
	b, err := os.ReadFile(out)
	return b, out, err
}

func TestAuthCLIRoundTrip(t *testing.T) {
	for _, par := range []bool{false, true} {
		f := newAuthFixture(t)
		err := f.encodeAuth(t, par, func() {
			encoderFlags.authKey, encoderFlags.to = f.alice.privPath, f.bob.pubPath
		})
		if err != nil {
			t.Fatalf("parallel=%v: encode: %v", par, err)
		}

		// Bob checks against a file holding mallory's and alice's keys.
		senders := filepath.Join(f.dir, "senders")
		os.WriteFile(senders, []byte(f.mallory.pubLine+"\n"+f.alice.pubLine+"\n"), 0644)
		got, _, err := f.decodeAuth(t, par, func() {
			decoderFlags.authKey, decoderFlags.from = f.bob.privPath, senders
		})
		if err != nil || string(got) != string(f.payload) {
			t.Fatalf("parallel=%v: decode: %v", par, err)
		}

		// A plain decode, without keys, still works: no format change.
		got, err = decodeFile(t, f.out, par, 1, 3)
		if err != nil || string(got) != string(f.payload) {
			t.Fatalf("parallel=%v: plain decode: %v", par, err)
		}
	}
}

// --auth-key works with --deniable, and with --decoy-input it tags the main
// (hidden) payload only.
func TestAuthCLILayouts(t *testing.T) {
	for _, par := range []bool{false, true} {
		f := newAuthFixture(t)
		fromAlice := func() { decoderFlags.authKey, decoderFlags.from = f.bob.privPath, f.alice.pubPath }

		if err := f.encodeAuth(t, par, func() {
			encoderFlags.authKey, encoderFlags.to = f.alice.privPath, f.bob.pubPath
			encoderFlags.deniable = true
		}); err != nil {
			t.Fatalf("parallel=%v: --deniable encode: %v", par, err)
		}
		if got, _, err := f.decodeAuth(t, par, fromAlice); err != nil || string(got) != string(f.payload) {
			t.Fatalf("parallel=%v: --deniable decode: %v", par, err)
		}

		decoyPath := filepath.Join(f.dir, "decoy.txt")
		if err := os.WriteFile(decoyPath, bytes.Repeat([]byte("nothing here. "), 30), 0600); err != nil {
			t.Fatal(err)
		}
		if err := f.encodeAuth(t, par, func() {
			encoderFlags.authKey, encoderFlags.to = f.alice.privPath, f.bob.pubPath
			encoderFlags.decoyInput, encoderFlags.decoyKey = decoyPath, "decoy pass"
		}); err != nil {
			t.Fatalf("parallel=%v: decoy encode: %v", par, err)
		}
		if got, _, err := f.decodeAuth(t, par, fromAlice); err != nil || string(got) != string(f.payload) {
			t.Fatalf("parallel=%v: hidden layer decode: %v", par, err)
		}
		// The decoy carries no tag.
		_, _, err := f.decodeAuth(t, par, func() { fromAlice(); decoderFlags.key = "decoy pass" })
		if err == nil || !strings.Contains(err.Error(), "not authenticated") {
			t.Fatalf("parallel=%v: decoy: got %v, want a not-authenticated error", par, err)
		}
	}
}

func TestAuthCLIUnverified(t *testing.T) {
	f := newAuthFixture(t)
	if err := f.encodeAuth(t, false, func() {
		encoderFlags.authKey, encoderFlags.to = f.mallory.privPath, f.bob.pubPath
	}); err != nil {
		t.Fatal(err)
	}
	fromAlice := func() { decoderFlags.authKey, decoderFlags.from = f.bob.privPath, f.alice.pubPath }

	// Written by mallory, checked against alice: refused, nothing written.
	_, out, err := f.decodeAuth(t, false, fromAlice)
	if err == nil || !strings.Contains(err.Error(), "not authenticated") {
		t.Fatalf("got %v, want a not-authenticated error", err)
	}
	if _, serr := os.Stat(out); serr == nil {
		t.Fatal("output written for an unverified payload")
	}

	// --allow-unverified writes it.
	got, _, err := f.decodeAuth(t, false, func() { fromAlice(); decoderFlags.allowUnverified = true })
	if err != nil || string(got) != string(f.payload) {
		t.Fatalf("--allow-unverified: %v", err)
	}

	// An image without any tag is refused the same way.
	if err := f.encodeAuth(t, false, func() {}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.decodeAuth(t, false, fromAlice); err == nil {
		t.Fatal("untagged image verified")
	}
}

func TestAuthCLIEncryptedKey(t *testing.T) {
	f := newAuthFixture(t)
	carol := newIdentity(t, f.dir, "carol", "s3cret")
	set := func() { encoderFlags.authKey, encoderFlags.to = carol.privPath, f.bob.pubPath }

	// No passphrase available and stdin is not a terminal.
	if err := f.encodeAuth(t, false, set); err == nil || !strings.Contains(err.Error(), "STEG_SSH_PASSPHRASE") {
		t.Fatalf("got %v, want a passphrase error", err)
	}
	t.Setenv("STEG_SSH_PASSPHRASE", "s3cret")
	if err := f.encodeAuth(t, false, set); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.decodeAuth(t, false, func() {
		decoderFlags.authKey, decoderFlags.from = f.bob.privPath, carol.pubPath
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAuthCLIGitHub(t *testing.T) {
	f := newAuthFixture(t)
	second := newIdentity(t, f.dir, "bob2", "")
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaPub, _ := ssh.NewPublicKey(&rsaKey.PublicKey)
	users := map[string]string{
		"bob":      f.bob.pubLine,
		"bob-two":  f.bob.pubLine + "\n" + second.pubLine,
		"alice":    string(ssh.MarshalAuthorizedKey(rsaPub)) + f.alice.pubLine,
		"rsa-only": string(ssh.MarshalAuthorizedKey(rsaPub)),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := users[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), ".keys")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintln(w, body)
	}))
	defer srv.Close()
	oldURL, oldClient := githubBaseURL, githubClient
	githubBaseURL, githubClient = srv.URL, srv.Client()
	t.Cleanup(func() { githubBaseURL, githubClient = oldURL, oldClient })

	for _, tc := range []struct{ user, want string }{
		{"bob-two", "has 2 ssh-ed25519 keys"},
		{"rsa-only", "no ssh-ed25519 key"},
		{"nobody", "404"},
	} {
		err := f.encodeAuth(t, false, func() { encoderFlags.authKey, encoderFlags.toGithub = f.alice.privPath, tc.user })
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("--to-github %s: got %v, want %q", tc.user, err, tc.want)
		}
	}

	if err := f.encodeAuth(t, false, func() {
		encoderFlags.authKey, encoderFlags.toGithub = f.alice.privPath, "bob"
	}); err != nil {
		t.Fatal(err)
	}
	// alice's GitHub keys include an RSA key, which is skipped.
	got, _, err := f.decodeAuth(t, false, func() {
		decoderFlags.authKey, decoderFlags.fromGithub = f.bob.privPath, "alice"
	})
	if err != nil || string(got) != string(f.payload) {
		t.Fatalf("--from-github: %v", err)
	}
}

func TestAuthCLIFlagErrors(t *testing.T) {
	f := newAuthFixture(t)
	for _, tc := range []struct {
		name string
		set  func()
		want string
	}{
		{"key without recipient", func() { encoderFlags.authKey = f.alice.privPath }, "needs --to"},
		{"recipient without key", func() { encoderFlags.to = f.bob.pubPath }, "need --auth-key"},
		{"two recipients", func() {
			encoderFlags.authKey, encoderFlags.to, encoderFlags.toGithub = f.alice.privPath, f.bob.pubPath, "bob"
		}, "cannot be combined"},
		{"rsa recipient file", func() {
			p := filepath.Join(f.dir, "rsa.pub")
			k, _ := rsa.GenerateKey(rand.Reader, 2048)
			sp, _ := ssh.NewPublicKey(&k.PublicKey)
			os.WriteFile(p, ssh.MarshalAuthorizedKey(sp), 0644)
			encoderFlags.authKey, encoderFlags.to = f.alice.privPath, p
		}, "no ssh-ed25519 key"},
	} {
		t.Run("encode/"+tc.name, func(t *testing.T) {
			err := f.encodeAuth(t, false, tc.set)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if _, serr := os.Stat(f.out); serr == nil {
				t.Fatal("output written despite the error")
			}
		})
	}

	// Decode flag errors fail before the image is even read.
	for _, tc := range []struct {
		name string
		set  func()
		want string
	}{
		{"key without senders", func() { decoderFlags.authKey = f.bob.privPath }, "needs --from"},
		{"senders without key", func() { decoderFlags.from = f.alice.pubPath }, "need --auth-key"},
		{"allow-unverified alone", func() { decoderFlags.allowUnverified = true }, "only applies"},
		{"two sources", func() {
			decoderFlags.authKey, decoderFlags.from, decoderFlags.fromGithub = f.bob.privPath, f.alice.pubPath, "alice"
		}, "cannot be combined"},
	} {
		t.Run("decode/"+tc.name, func(t *testing.T) {
			_, _, err := f.decodeAuth(t, false, tc.set)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}

	// Too large to authenticate, checked before the password prompt: with no
	// password available, reaching the prompt would fail differently.
	big := filepath.Join(f.dir, "big.bin")
	os.WriteFile(big, make([]byte, 96*96*3/8-56-10), 0600)
	setGlobals(t, false, 1, 3)
	encoderFlags.inputImage, encoderFlags.inputMessage, encoderFlags.outputImage = f.carrier, big, f.out
	encoderFlags.authKey, encoderFlags.to = f.alice.privPath, f.bob.pubPath
	if err := runEncode(); err == nil || !strings.Contains(err.Error(), "too large to authenticate") {
		t.Fatalf("got %v, want a too-large-to-authenticate error", err)
	}
}
