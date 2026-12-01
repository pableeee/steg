package sshkey

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// ParseAuthorizedKeys reads every key in an authorized_keys-style file (one
// key per line, as in ~/.ssh/*.pub or https://github.com/USER.keys) and
// returns the ssh-ed25519 ones. skipped counts the keys of other types.
// Blank lines and comments are ignored; a malformed line is an error.
func ParseAuthorizedKeys(data []byte) (keys []PublicKey, skipped int, err error) {
	// One line at a time: ssh.ParseAuthorizedKey on the rest of the file would
	// silently skip a malformed line and fail on trailing comment lines.
	for n, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		pub, comment, _, _, perr := ssh.ParseAuthorizedKey(line)
		if perr != nil {
			return nil, 0, fmt.Errorf("parse public keys: line %d: %w", n+1, perr)
		}
		cp, ok := pub.(ssh.CryptoPublicKey)
		if !ok {
			skipped++
			continue
		}
		edPub, ok := cp.CryptoPublicKey().(ed25519.PublicKey)
		if !ok {
			skipped++
			continue
		}
		k, kerr := NewPublicKey(edPub, comment)
		if kerr != nil {
			return nil, 0, fmt.Errorf("parse public keys: line %d: %w", n+1, kerr)
		}
		keys = append(keys, k)
	}
	return keys, skipped, nil
}

// DefaultGitHubURL is where GitHub publishes every user's SSH public keys, as
// DefaultGitHubURL + "/" + user + ".keys".
const DefaultGitHubURL = "https://github.com"

// GitHubTimeout bounds a FetchGitHubKeys request.
const GitHubTimeout = 15 * time.Second

// maxKeysResponse caps the size of a .keys response.
const maxKeysResponse = 1 << 20

// githubUser is GitHub's username syntax: up to 39 alphanumerics or single
// hyphens, not starting or ending with a hyphen.
var githubUser = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9]|-[A-Za-z0-9]){0,38}$`)

// FetchGitHubKeys downloads the public keys GitHub publishes for user and
// returns the ssh-ed25519 ones (see ParseAuthorizedKeys). baseURL is normally
// DefaultGitHubURL; tests point it at a local server. A user with no
// ssh-ed25519 key is an error that says how many keys of other types it has.
func FetchGitHubKeys(ctx context.Context, client *http.Client, baseURL, user string) ([]PublicKey, error) {
	if !githubUser.MatchString(user) {
		return nil, fmt.Errorf("invalid GitHub username %q", user)
	}
	if client == nil {
		client = &http.Client{Timeout: GitHubTimeout}
	}
	url := strings.TrimRight(baseURL, "/") + "/" + user + ".keys"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch %s: %s", url, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxKeysResponse+1))
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", url, err)
	}
	if len(body) > maxKeysResponse {
		return nil, fmt.Errorf("fetch %s: response larger than %d bytes", url, maxKeysResponse)
	}
	keys, skipped, err := ParseAuthorizedKeys(body)
	if err != nil {
		return nil, fmt.Errorf("GitHub user %s: %w", user, err)
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("GitHub user %s has no ssh-ed25519 key (%d key(s) of other types)", user, skipped)
	}
	for i := range keys {
		keys[i].Comment = "github.com/" + user
	}
	return keys, nil
}
