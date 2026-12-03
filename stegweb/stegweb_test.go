package stegweb

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/image/bmp"

	"github.com/pableeee/steg/steg"
)

// carrier returns an opaque noisy PNG of w×h.
func carrier(t *testing.T, w, h int) []byte {
	t.Helper()
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	if _, err := rand.Read(m.Pix); err != nil {
		t.Fatal(err)
	}
	for i := 3; i < len(m.Pix); i += 4 {
		m.Pix[i] = 255
	}
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

type identity struct {
	priv    []byte // OpenSSH private key file
	pubLine []byte // authorized_keys line
}

func newIdentity(t *testing.T, name, passphrase string) identity {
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
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))) + " " + name + "\n"
	return identity{priv: pem.EncodeToMemory(block), pubLine: []byte(line)}
}

func TestRoundTripLayouts(t *testing.T) {
	img := carrier(t, 96, 96)
	payload := []byte("meet at the usual place")
	for _, tc := range []struct {
		name string
		req  EncodeRequest
	}{
		{"full", EncodeRequest{}},
		{"deniable", EncodeRequest{Deniable: true}},
		{"decoy", EncodeRequest{HasDecoy: true, Decoy: []byte("grocery list: eggs, milk, bread"), DecoyPassword: []byte("decoy")}},
		{"2 bits, 1 channel", EncodeRequest{Settings: Settings{BitsPerChannel: 2, Channels: 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.req
			req.Carrier, req.Payload, req.Password = img, payload, []byte("main")
			out, err := Encode(req)
			if err != nil {
				t.Fatal(err)
			}
			res, err := Decode(DecodeRequest{Image: out, Password: []byte("main"), Settings: req.Settings})
			if err != nil || !bytes.Equal(res.Payload, payload) || res.Checked {
				t.Fatalf("decode: %q, checked %v, err %v", res.Payload, res.Checked, err)
			}
			if req.HasDecoy {
				res, err := Decode(DecodeRequest{Image: out, Password: []byte("decoy")})
				if err != nil || !bytes.Equal(res.Payload, req.Decoy) {
					t.Fatalf("decoy: %q, err %v", res.Payload, err)
				}
			}
			if _, err := Decode(DecodeRequest{Image: out, Password: []byte("wrong"), Settings: req.Settings}); !errors.Is(err, ErrNothingFound) {
				t.Fatalf("wrong password: %v", err)
			}
		})
	}
}

// The output is a PNG the CLI's library reads with the same settings, and a
// BMP carrier works too and still gives a PNG.
func TestOutputIsPlainSteg(t *testing.T) {
	out, err := Encode(EncodeRequest{Carrier: carrier(t, 64, 64), Payload: []byte("x"), Password: []byte("pw")})
	if err != nil {
		t.Fatal(err)
	}
	m, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	got, err := steg.Decode(toRGBA(m), []byte("pw"), 1, 3)
	if err != nil || string(got) != "x" {
		t.Fatalf("steg.Decode: %q, %v", got, err)
	}

	var bm bytes.Buffer
	if err := bmp.Encode(&bm, m); err != nil {
		t.Fatal(err)
	}
	out, err = Encode(EncodeRequest{Carrier: bm.Bytes(), Payload: []byte("from bmp"), Password: []byte("pw")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := png.Decode(bytes.NewReader(out)); err != nil {
		t.Fatalf("BMP carrier did not give a PNG: %v", err)
	}
}

func TestEncodeRejects(t *testing.T) {
	img := carrier(t, 64, 64)
	c, err := ImageCapacity(img, Settings{})
	if err != nil {
		t.Fatal(err)
	}
	if c.Width != 64 || c.Full <= c.Deniable || c.FullAuth != c.Full-steg.AuthTagSize {
		t.Fatalf("capacity %+v", c)
	}

	transparent := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	transparent.Set(1, 1, color.NRGBA{1, 2, 3, 4})
	var tb bytes.Buffer
	png.Encode(&tb, transparent)

	for _, tc := range []struct {
		name, want string
		req        EncodeRequest
	}{
		{"no password", "password is required", EncodeRequest{Carrier: img, Payload: []byte("x")}},
		{"not an image", "not a PNG", EncodeRequest{Carrier: []byte("\xff\xd8\xff jpeg-ish"), Payload: []byte("x"), Password: []byte("p")}},
		{"transparent", "transparent", EncodeRequest{Carrier: tb.Bytes(), Payload: []byte("x"), Password: []byte("p")}},
		{"too large", "too large", EncodeRequest{Carrier: img, Payload: make([]byte, c.Full+1), Password: []byte("p")}},
		{"fits without deniable", "fits without deniable", EncodeRequest{Carrier: img, Payload: make([]byte, c.Deniable+1), Password: []byte("p"), Deniable: true}},
		{"same passwords", "must differ", EncodeRequest{Carrier: img, Payload: []byte("x"), Password: []byte("p"), HasDecoy: true, Decoy: []byte("y"), DecoyPassword: []byte("p")}},
		{"decoy smaller", "decoy", EncodeRequest{Carrier: img, Payload: make([]byte, 200), Password: []byte("p"), HasDecoy: true, Decoy: []byte("y"), DecoyPassword: []byte("d")}},
		{"half auth", "both", EncodeRequest{Carrier: img, Payload: []byte("x"), Password: []byte("p"), AuthKey: []byte("k")}},
		{"bad settings", "bits per channel", EncodeRequest{Carrier: img, Payload: []byte("x"), Password: []byte("p"), Settings: Settings{BitsPerChannel: 9}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Encode(tc.req); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSenderAuth(t *testing.T) {
	alice := newIdentity(t, "alice", "")
	bob := newIdentity(t, "bob", "bob-pass")
	carol := newIdentity(t, "carol", "")
	img := carrier(t, 96, 96)

	_, err := Encode(EncodeRequest{Carrier: img, Payload: []byte("hi"), Password: []byte("p"),
		AuthKey: bob.priv, Recipient: alice.pubLine})
	if !errors.Is(err, ErrPassphraseNeeded) {
		t.Fatalf("encrypted key without passphrase: %v", err)
	}
	if _, err := Encode(EncodeRequest{Carrier: img, Payload: []byte("hi"), Password: []byte("p"),
		AuthKey: alice.priv, Recipient: append(bob.pubLine, carol.pubLine...)}); err == nil || !strings.Contains(err.Error(), "one key") {
		t.Fatalf("two recipient keys: %v", err)
	}

	for _, deniable := range []bool{false, true} {
		out, err := Encode(EncodeRequest{Carrier: img, Payload: []byte("hi bob"), Password: []byte("p"), Deniable: deniable,
			AuthKey: alice.priv, Recipient: bob.pubLine})
		if err != nil {
			t.Fatal(err)
		}
		res, err := Decode(DecodeRequest{Image: out, Password: []byte("p"),
			AuthKey: bob.priv, AuthPassphrase: []byte("bob-pass"), Senders: append(carol.pubLine, alice.pubLine...)})
		if err != nil || !res.Checked || !res.Verified || res.Comment != "alice" || string(res.Payload) != "hi bob" {
			t.Fatalf("deniable %v: %+v, %v", deniable, res, err)
		}
		// Carol is not the sender: still decodes, unverified.
		res, err = Decode(DecodeRequest{Image: out, Password: []byte("p"),
			AuthKey: bob.priv, AuthPassphrase: []byte("bob-pass"), Senders: carol.pubLine})
		if err != nil || !res.Checked || res.Verified || string(res.Payload) != "hi bob" {
			t.Fatalf("wrong sender: %+v, %v", res, err)
		}
		// Without a check, the tag is invisible.
		res, err = Decode(DecodeRequest{Image: out, Password: []byte("p")})
		if err != nil || res.Checked || string(res.Payload) != "hi bob" {
			t.Fatalf("no check: %+v, %v", res, err)
		}
	}

	// A decoy with a signed hidden payload: only the hidden one is tagged.
	out, err := Encode(EncodeRequest{Carrier: img, Payload: []byte("signed"), Password: []byte("p"),
		HasDecoy: true, Decoy: []byte("the decoy, at least as long"), DecoyPassword: []byte("d"),
		AuthKey: alice.priv, Recipient: bob.pubLine})
	if err != nil {
		t.Fatal(err)
	}
	res, err := Decode(DecodeRequest{Image: out, Password: []byte("d"),
		AuthKey: bob.priv, AuthPassphrase: []byte("bob-pass"), Senders: alice.pubLine})
	if err != nil || res.Verified {
		t.Fatalf("decoy should be unverified: %+v, %v", res, err)
	}

	if _, err := Decode(DecodeRequest{Image: out, Password: []byte("p"), AuthKey: bob.priv}); err == nil {
		t.Fatal("auth key without senders accepted")
	}
	if _, err := Decode(DecodeRequest{Image: out, Password: []byte("p"), AuthKey: bob.priv, Senders: alice.pubLine}); !errors.Is(err, ErrPassphraseNeeded) {
		t.Fatalf("encrypted recipient key without passphrase: %v", err)
	}
}
