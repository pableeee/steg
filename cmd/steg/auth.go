package main

import (
	"context"
	"crypto/ecdh"
	"fmt"
	"net/http"
	"os"
	"syscall"

	"github.com/pableeee/steg/sshkey"
	"github.com/pableeee/steg/steg"
	"golang.org/x/term"
)

// Deniable sender authentication with SSH keys (docs/adr-003-deniable-sender-auth.md).
// Everything here is optional: without --auth-key, encode and decode behave
// exactly as before.

// githubBaseURL and githubClient are where --to-github / --from-github fetch
// keys from; tests point them at a local server.
var (
	githubBaseURL              = sshkey.DefaultGitHubURL
	githubClient  *http.Client = nil // nil: sshkey's default client with GitHubTimeout
)

// keySource is a set of candidate public keys and a label for messages.
type keySource struct {
	label string
	keys  []sshkey.PublicKey
}

// checkEncodeAuthFlags validates the encode authentication flags before any
// file is read or password prompted.
func checkEncodeAuthFlags() error {
	f := encoderFlags
	hasTo := f.to != "" || f.toGithub != ""
	switch {
	case f.to != "" && f.toGithub != "":
		return fmt.Errorf("--to and --to-github cannot be combined: authenticate for one recipient")
	case f.authKey == "" && hasTo:
		return fmt.Errorf("--to/--to-github need --auth-key: the sender's SSH private key")
	case f.authKey != "" && !hasTo:
		return fmt.Errorf("--auth-key needs --to FILE or --to-github USER: the tag is computed for one recipient")
	}
	return nil
}

// checkDecodeAuthFlags validates the decode authentication flags.
func checkDecodeAuthFlags() error {
	f := decoderFlags
	hasFrom := f.from != "" || f.fromGithub != ""
	switch {
	case f.from != "" && f.fromGithub != "":
		return fmt.Errorf("--from and --from-github cannot be combined")
	case f.authKey == "" && hasFrom:
		return fmt.Errorf("--from/--from-github need --auth-key: the recipient's SSH private key")
	case f.authKey != "" && !hasFrom:
		return fmt.Errorf("--auth-key needs --from FILE or --from-github USER: the senders to check against")
	case f.allowUnverified && !hasFrom:
		return fmt.Errorf("--allow-unverified only applies with --from or --from-github")
	}
	return nil
}

// loadAuthKey reads an ssh-ed25519 private key. An encrypted key's passphrase
// comes from STEG_SSH_PASSPHRASE or a prompt.
func loadAuthKey(path string) (*sshkey.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	k, err := sshkey.ParsePrivateKey(data, sshPassphrase)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return k, nil
}

func sshPassphrase() ([]byte, error) {
	if env := os.Getenv("STEG_SSH_PASSPHRASE"); env != "" {
		return []byte(env), nil
	}
	if !term.IsTerminal(int(syscall.Stdin)) {
		return nil, fmt.Errorf("the SSH key is encrypted: set STEG_SSH_PASSPHRASE or run on a terminal")
	}
	fmt.Fprint(os.Stderr, "SSH key passphrase: ")
	pp, err := term.ReadPassword(int(syscall.Stdin))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return nil, fmt.Errorf("unable to read passphrase: %w", err)
	}
	return pp, nil
}

// loadPublicKeys returns the ssh-ed25519 keys of an authorized_keys-style file
// or of a GitHub user, whichever is given.
func loadPublicKeys(file, githubUser string) (keySource, error) {
	if githubUser != "" {
		ctx, cancel := context.WithTimeout(context.Background(), sshkey.GitHubTimeout)
		defer cancel()
		keys, err := sshkey.FetchGitHubKeys(ctx, githubClient, githubBaseURL, githubUser)
		if err != nil {
			return keySource{}, err
		}
		return keySource{label: "github.com/" + githubUser, keys: keys}, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return keySource{}, err
	}
	keys, skipped, err := sshkey.ParseAuthorizedKeys(data)
	if err != nil {
		return keySource{}, fmt.Errorf("%s: %w", file, err)
	}
	if len(keys) == 0 {
		return keySource{}, fmt.Errorf("%s has no ssh-ed25519 key (%d key(s) of other types)", file, skipped)
	}
	return keySource{label: file, keys: keys}, nil
}

// resolveSenderAuth loads the sender key and the single recipient key for an
// authenticated encode, or returns nil when --auth-key is not set.
func resolveSenderAuth() (*steg.SenderAuth, error) {
	f := encoderFlags
	if f.authKey == "" {
		return nil, nil
	}
	src, err := loadPublicKeys(f.to, f.toGithub)
	if err != nil {
		return nil, err
	}
	if len(src.keys) != 1 {
		return nil, fmt.Errorf("%s has %d ssh-ed25519 keys; the tag is for one key: "+
			"save the one to use to a file and pass it with --to", src.label, len(src.keys))
	}
	sender, err := loadAuthKey(f.authKey)
	if err != nil {
		return nil, err
	}
	auth := &steg.SenderAuth{Sender: sender.X25519, Recipient: src.keys[0].X25519}
	// Reject an unusable recipient key (a low-order point) now, before the
	// password prompt.
	if err := auth.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", src.label, err)
	}
	return auth, nil
}

// recipientCheck is what decode verifies the sender tag with.
type recipientCheck struct {
	senders steg.Senders
	source  keySource
}

// resolveRecipientCheck loads the recipient key and the candidate senders, or
// returns nil when --auth-key is not set.
func resolveRecipientCheck() (*recipientCheck, error) {
	f := decoderFlags
	if f.authKey == "" {
		return nil, nil
	}
	src, err := loadPublicKeys(f.from, f.fromGithub)
	if err != nil {
		return nil, err
	}
	recipient, err := loadAuthKey(f.authKey)
	if err != nil {
		return nil, err
	}
	cands := make([]*ecdh.PublicKey, len(src.keys))
	for i, k := range src.keys {
		cands[i] = k.X25519
	}
	return &recipientCheck{
		senders: steg.Senders{Recipient: recipient.X25519, Candidates: cands},
		source:  src,
	}, nil
}

// report turns the index DecodeAuth returned into the message decode prints,
// or into an error when the payload is not authenticated and
// --allow-unverified is not set.
func (c *recipientCheck) report(index int) error {
	if index >= 0 {
		k := c.source.keys[index]
		who := c.source.label
		if k.Comment != "" && k.Comment != who {
			who += " (" + k.Comment + ")"
		}
		fmt.Fprintf(os.Stderr, "authenticated: from %s (ssh-ed25519 %s)\n", who, k.Fingerprint())
		return nil
	}
	if decoderFlags.allowUnverified {
		fmt.Fprintf(os.Stderr, "warning: NOT authenticated by any key in %s; "+
			"writing the payload anyway (--allow-unverified)\n", c.source.label)
		return nil
	}
	return fmt.Errorf("not authenticated by any key in %s: the image carries no sender tag, "+
		"or it is from someone else or for another recipient; nothing written "+
		"(use --allow-unverified to write it anyway)", c.source.label)
}
