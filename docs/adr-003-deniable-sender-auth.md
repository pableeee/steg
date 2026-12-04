# ADR-003: Deniable sender authentication with SSH keys

Status: implemented (`steg.EncodeAuth` / `DecodeAuth`, package `sshkey`, CLI
`--auth-key`, `--to`, `--to-github`, `--from`, `--from-github`,
`--allow-unverified`).

## Goal

Let the recipient know who wrote a payload, without giving anyone, the
recipient included, a way to prove it to a third party.

The container's HMAC tag proves only "someone who knows the password made
this"; with a shared password that can be any of several people. A signature
(Ed25519) would identify the author, but it is transferable proof: whoever
decodes the image can show it to anyone, and can re-embed the signed payload
in another image that still verifies, so a payload signed by one person can be
passed off as theirs in a context they never chose. For a tool built around
deniability that is the wrong property. This ADR uses deniable authentication
instead, the construction behind NaCl `crypto_box` and the authentication in
OTR and Signal.

## Decisions

- Keys are the users' existing `ssh-ed25519` keys. Authentication is optional.
- The password stays: it still derives every key of the container and still
  decides who can read the payload. Authentication is an extra inside it.
- The tag is 16 bytes and lives in the padding: no format change, no header,
  works the same in both layouts of ADR-002, grouped and full, because they
  share the padded block.
- One recipient per image. Only the main payload is authenticated: with a
  decoy (ADR-002), the hidden layer carries the tag and the decoy does not.
- A requested check that fails is an error; `--allow-unverified` writes the
  payload anyway, with a warning.
- No GitHub key cache; the matching key's fingerprint is always printed.
- No new dependency.

## Scheme

Keys are converted to X25519 the way `age` does for SSH recipients (and
libsodium's `crypto_sign_ed25519_*_to_curve25519`):

- private: the X25519 scalar is the first 32 bytes of SHA-512(Ed25519 seed),
  clamped (RFC 8032 §5.1.5, RFC 7748 §5);
- public: the Edwards y coordinate maps to the Montgomery u coordinate,
  u = (1 + y) / (1 − y) mod 2^255 − 19 (RFC 7748 §4.1). It is computed with
  `math/big` (public data, so constant time does not matter), after checking
  that the encoding is a point on the curve and not the identity.

Sender S, recipient R, and the image's 16-byte salt:

    ss      = X25519(s_priv, R_pub) = X25519(r_priv, S_pub)
    authKey = HKDF-SHA256(ikm = ss, salt = image salt,
                          info = "github.com/pableeee/steg sender auth v1" ‖ S_pub ‖ R_pub)
    tag     = HMAC-SHA256(authKey, payload)[:16]

The public keys enter `info` sender first, so a payload from S to R does not
verify as one from R to S (reflection). The salt makes every image's key
different.

## Where the tag goes

The padded block the container encrypts and authenticates is

    [4 B real length][payload][random padding]

An authenticated encode reserves the first 16 bytes of the padding and writes
the tag there:

    [4 B real length][payload][16 B tag][random padding]

The encoder sizes every bucket for `payload + 16`, authenticated or not, so
the tag always fits and the block length does not depend on it; the
authenticated capacity is `CapacityBytes − 16` (`AuthCapacityBytes`). The tag
depends on the salt, which exists only once the salt is written, so the
encoder builds the padded block first and fills the tag in after
`prepareEncode`, before writing the stream.

Consequences:

- **No format change.** Every decoder, old or new, reads the payload; the tag
  is padding to it. Old images decode exactly as before.
- **No flag to leak.** Without the right keys the 16 bytes are
  indistinguishable from padding, so even the password holder cannot tell
  whether a payload carries a tag. "Not authenticated" and "authenticated by
  someone else" are the same answer, by design.
- **A false match** on an image with no tag means 16 random bytes equal a
  given HMAC: probability 2^−128 per candidate key.
- **Same block length either way.** The password holder decrypts the whole
  padded block, so they see the real length and the block length. When only
  authenticated payloads were sized for `payload + 16`, a payload in the 16
  bytes below a bucket edge (45 to 60 bytes, 109 to 124, and so on) got a
  block one bucket larger than its length needed, which revealed the tag: a
  50-byte payload wrote a 64-byte block unsigned and a 128-byte one signed.
  Since the fix (2026-12-04) every block is sized for `payload + 16`, so the
  length alone fixes the block. Unsigned payloads in those windows pay a
  larger bucket; capacity does not change, since a payload too large for the
  tag room fills the carrier as before. The decoy rule (ADR-002) follows the
  same buckets, so authenticating the hidden payload never changes which
  decoys are accepted. `steg/tagbucket_internal_test.go` pins both
  invariants, through the real encoders in every layout. Images encoded
  before the fix decode unchanged; those signed in the window still show the
  oversized block.
- **Cost.** Payloads of up to 44 bytes stay in the 64-byte bucket, signed or
  not.

## Properties

- **Third parties cannot forge.** A valid tag needs s_priv or r_priv.
- **Deniable.** R can compute a tag that verifies as from S (R has ss too), so
  a tag convinces R and nobody else. Under coercion an authenticated payload
  proves nothing about its author.
- **Hidden.** Nothing outside the encryption marks an authenticated payload,
  and nothing inside names the sender; the recipient tries its candidates.
- **Key-compromise impersonation (KCI).** Whoever steals r_priv can forge
  payloads R accepts as from any sender. Inherent to static-static
  Diffie-Hellman; accepted and documented.
- **No forward secrecy for authentication.** A later leak of either private
  key lets the holder forge tags between that pair, including for old salts.
  Confidentiality is unaffected: it rests on the password.
- **Replay inside the pair.** The tag binds the payload to the salt, not to the
  pixels; R can re-embed S's payload into another image with the same salt and
  it still verifies for R. That convinces only R, who already had it.

## API

Package `steg` works with `crypto/ecdh` X25519 keys and knows nothing about
SSH:

- `EncodeAuth` / `EncodeAuthParallel(m, pass, r, bpc, ch, SenderAuth{Sender, Recipient})`
  (full layout), `EncodeDeniableAuth` / `EncodeDeniableAuthParallel` (grouped layout),
  `EncodeLayersAuth` / `EncodeLayersAuthParallel(m, decoy, hidden, …)` (tag on
  the hidden layer only).
- `DecodeAuth` / `DecodeAuthParallel(m, pass, bpc, ch, v Verifier) (payload, index, error)`:
  `index` is the matching key, or −1. A −1 is not an error; the caller decides.
  The check reuses the decoded block and salt: no second Argon2id call.
- `Verifier` is implemented by `Senders{Recipient, Candidates}` (the
  recipient) and `*SenderAuth` (the sender re-checking what it wrote, used by
  the CLI's write-verify-rename).

New functions rather than options on `Encode`/`Decode`, because those are used
as function values with fixed signatures (tests, and possibly callers), and a
variadic parameter would break them.

Package `sshkey` does the SSH side: `ParsePrivateKey` (OpenSSH format,
passphrase callback for encrypted keys), `ParseAuthorizedKeys`,
`FetchGitHubKeys` (`https://github.com/USER.keys`, username validated,
timeout, 1 MiB limit), the conversions, and fingerprints.

## CLI

    steg encode -i in.png -f msg.txt -o out.png --auth-key ~/.ssh/id_ed25519 --to-github alice
    steg decode -i out.png -o msg.txt --auth-key ~/.ssh/id_ed25519 --from-github pableeee
    # stderr: authenticated: from github.com/pableeee (ssh-ed25519 SHA256:…)

- `--to` / `--to-github` must resolve to exactly one ssh-ed25519 key (the tag
  is for one key); a GitHub user with several must be given as a file.
- `--from` / `--from-github` may hold several keys; any match verifies. Keys of
  other types are skipped.
- Encrypted private keys: `STEG_SSH_PASSPHRASE`, else a prompt. `ssh-agent`
  cannot be used: it only signs, and X25519 needs the scalar.
- Keys are loaded and GitHub is queried before the password prompt, and an
  authenticated payload's size is checked first, so mistakes fail fast.

## Tests

- Conversion vectors computed independently with `filippo.io/edwards25519`
  (`Point.BytesMontgomery`, what `age` uses), in a scratch module so steg does
  not depend on it; plus a check on 200 random keys that X25519 of the
  converted private key equals the converted public key (two unrelated
  computations).
- Tag vector computed independently in Python (HKDF written out per RFC 5869).
- Round trips (sequential, parallel, mixed), plain decode of authenticated
  images, untagged image, wrong sender, wrong recipient, reflection, flipped
  tag bits, other salt, capacity edge, CLI flags, encrypted keys, GitHub via
  `httptest` (RSA-only users, users with several keys, 404).

## Later

- TOFU pinning of GitHub keys (warn when a user's keys change).
- Several recipients (one tag per recipient, sized into the bucket).
- Authenticating the decoy layer of ADR-002.
- Encrypting to the recipient with the same Diffie-Hellman secret, so no
  password is needed (the original "public-key mode").
