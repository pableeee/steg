# Backlog

Tentative ideas for making `steg` stand out among steganography tools. None of
this is committed work; items move to the README's [Next steps](../README.md#next-steps)
or get a design doc when they are picked up.

What already sets the tool apart is that every property is measured: LSB
matching, bounded padding and the padding floor were each justified with
`stegbench` numbers. The items below keep to that: each one says how its
effect would be measured.

Not repeated here, because they are already in the README: adaptive embedding
(STC), closing the loop with `detect`, pipe mode, lossless WebP, streaming
decode and 16-bit carriers.

## How these ideas came up

In April 2026 someone working on Theo's second crypto puzzle
(`Microck/theo-puzzle-notes-2026-04-23`, `scripts/theo-steg-try.go`) ported the
v1 key derivation of this tool from its docs to test whether the puzzle
ciphertext was a `steg` container. Nobody imported the package; they
reimplemented it from the spec. That suggests two directions: features few
other tools have, and making the format easy to reimplement correctly.

## Distinctive features

### 1. Deniable layers (two passwords, two payloads) — done (PR #12)

One image, two payloads, each under its own password. Under coercion the owner
reveals the decoy password; nothing in the image proves another layer exists.
Implemented as the grouped layout, opt-in with `--deniable` (implied by
`--decoy-input`): the carrier is split into two disjoint pixel groups per
image, and both always get streams of equal length: payload plus chaff
(random data no password decodes), or decoy plus hidden payload. The decoy
must be at least as large as the hidden payload. Without the flag steg uses
the whole-carrier layout, as before.

Design, rejected alternative and measurements:
[adr-002-deniable-layers.md](adr-002-deniable-layers.md).

Measured with `stegbench -layers` (3,000 BOSSbase images): before chaff, an
attacker with the decoy password reached P_E 0.41 at 60 bytes and 0.12 at
1 KiB; with chaff, that attacker, one that only knows the public partition and
whole-image SPAM are all at P_E ≈ 0.50 from 60 bytes to a whole group, at 1
and 3 channels, with the sequential and the parallel encoder. The cost: a
single payload is detected against its cover like one of twice the rate,
which is why the layout is not the default.

Left for later: a colour corpus and an attacker that compares channels
(BOSSbase is grayscale), richer features (SRM-style), and the decoy's size as
circumstantial evidence.

### 2. JPEG carriers that survive messaging apps

The "Lossy formats unsupported" limitation is rated High: a PNG sent as a
photo through a messaging app is converted to JPEG and the payload is lost.
The goal is an encode mode whose output is a JPEG that still decodes after
the app has processed it. Embedding goes in the quantized DCT coefficients,
as in F5, nsF5 and J-UNIWARD. The Go standard library does not expose
coefficients, so this needs a JPEG coefficient reader and writer of our own
(baseline Huffman to write; progressive to read, since the iPhone client
writes progressive files).

**The channel is the sender's client.** WhatsApp is end-to-end encrypted, so
the server cannot recompress: whatever happens to the image happens in the
sending app, and differs per client. Measured on 2026-12-01 with one test
photo (1024×1536), one PC and one iPhone:

| sender | input | what arrives |
|---|---|---|
| WhatsApp on PC | PNG | JPEG, longest side ≤ 1600, IJG quality 92 exactly, 4:2:0, baseline |
| WhatsApp on PC | JPEG ≤ 1600 px (q50, q75, q90, 4:4:4) | byte-identical file |
| iPhone, first batch | JPEG 1024×1536 | same size, a non-standard table (steps 4–19), 4:2:0, progressive |
| iPhone, later sends | JPEG 1024×1536 | resized to 853×1280, IJG quality 75, 4:2:0, progressive |

What made the iPhone pick one recipe or the other is unknown (HD toggle,
upload-quality setting, Wi-Fi vs mobile data and the way the photo was picked
are the candidates). Android is not measured.

**Stability of the aggressive iPhone recipe** (853×1280, q75), measured by
sending its own output through it again:

- Unmodified image: 99.93% of luma coefficients identical; among coefficients
  with |c| ≥ 2, 0.56% changed; 98.9% of 8×8 blocks untouched.
- Probe with 63,996 known bits in the parity of every AC luma coefficient with
  |c| ≥ 2 (about half of them changed by ±1): bit error rate 0.80% (514
  errors), in 175 of 17,120 blocks; 237 of 7,999 bytes damaged; up to 48 bad
  bytes in one run of 255, 7.6 on average.
- By magnitude: 0.3% for |c| = 2, 0.6% for 3–7, 2.8% for |c| ≥ 8. By
  frequency: 0.7–0.8% for u+v ≤ 4, 2.1% for 5–7.
- The set "|c| ≥ 2" is not stable: 52 coefficients left it and 66 entered.

What that asks of the design:

- Prepare the carrier for the channel first (resize to ≤ 1280 px, compress
  with the channel's tables, 4:2:0), then embed. An image that is already the
  channel's output is close to a fixed point of it.
- Positions must come from the key alone, never from coefficient values, or
  the receiver loses synchronisation (insertions and deletions, which
  Reed–Solomon does not correct).
- Errors are bursty per block; the keyed pseudorandom order already spreads
  them. Reed–Solomon with about 15% parity then covers the measured rate.
  Shares the erasure-coding work of item 4.
- Avoid large coefficients and high frequencies.
- Raw capacity in that image was 8 KB at full load; a realistic figure is
  1–3 KB per photo, unmeasured.
- A profile per channel (tables, maximum side, subsampling), since clients
  change. The PC path needs no error correction at all.

Still to measure: more images and devices, Android, the mild iPhone recipe
with a payload, whether the sender can force a recipe, other apps (Telegram,
Signal, Discord), and detectability with a JPEG feature set (for example
CC-JRM or DCTR) against nsF5 as the baseline; `stegbench` only handles pixels
today.

### 3. Deniable sender authentication with SSH keys — done (PR #13)

Optional `--auth-key` / `--to*` / `--from*`: a 16-byte tag derived from
X25519 between the sender's and recipient's `ssh-ed25519` keys, stored at the
start of the padding, so the format is unchanged and the tag is invisible even
to whoever holds the password. It convinces the recipient and nobody else.
Design: [adr-003-deniable-sender-auth.md](adr-003-deniable-sender-auth.md).

Left for later: TOFU pinning of GitHub keys, several recipients per image,
authenticating the decoy layer, and encrypting to the recipient's key with no
password at all (the original "public-key mode": the X25519 secret is already
there; what is missing is a way to store an ephemeral key that looks random,
e.g. Elligator 2, or reusing static-static DH and accepting no forward
secrecy).

### 4. Spreading a payload across several images

One mechanism, two use cases: split a payload into n parts so that any k of
them recover it.

    steg encode --split 5 -i a.png -i b.png -i c.png -i d.png -i e.png -f msg.txt -o out_%d.png
    steg encode --split 5 --need 3 ...
    steg decode --dir ~/photos -o msg.txt          # or -i FILE repeated

| Use case | Flags | Each image carries | Total hidden |
|---|---|---|---|
| Less detectable / more capacity | `--split 5` (k = n) | M/5 | M |
| Survive lost images | `--split 5 --need 3` | M/3 | 5M/3 |
| Maximum redundancy | `--split 5 --need 1` | M | 5M |

A smaller k buys robustness with detectability. Underneath it is one erasure
code (Reed–Solomon): with k = n it adds no parity and is a plain split. Parts
can be sized to each carrier's capacity when carriers differ.

**Why splitting lowers detectability, and its limit.** Detectability follows
the embedding rate, and the square root law (Ker, Fridrich et al.) says the
evidence a payload leaves grows roughly as payload² / pixels. With k = n
parts of M/n in n carriers of N pixels, each image alone carries about n²
times less evidence. An attacker who knows which images belong together and
pools them (pooled steganalysis, Ker 2006–2007) collects n · (M/n)² / N =
M² / (nN): the same as one carrier n times larger. The gain is real either
way; against a pooling attacker it comes from the extra pixels. Hiding the
parts among unrelated images makes pooling a guess.

**No visible marker.** Nothing in an image may link it to the other parts:
any marker lets an attacker find and pool them. Each part is an ordinary
`steg` image with its own random salt (a shared salt would link the images in
plaintext). The password is the index: `decode --dir` runs Argon2id once per
image, keeps the ones whose HMAC verifies, and discards the rest. Cost is one
KDF call per image (tens of ms, parallel across cores): seconds for 100
images, under a minute for 1,000. File names and order do not matter.

**Part header, inside the encrypted payload** (a layer on top of the format,
like sender authentication; no format change):

    [8 B message id][part index][n][k][total length][part data]

The message id keeps parts of different messages under the same password
apart. With k < n the decoder scans everything, reconstructs as soon as it has
k parts of one id, and reports "2 of 3 needed parts of message X" otherwise.

**Encrypt before splitting.** With a plain split (or the data shards of a
systematic Reed–Solomon code), whoever has the password and fewer than k
images reads fragments of the plaintext. Encrypt the whole payload with a
random key first and split the ciphertext together with that key (an
all-or-nothing transform), so fewer than k parts reveal nothing even with the
password. About 32 bytes per part; do it always.

**Measure:** a `stegbench` mode that embeds M/n in each of n images and
reports P_E per image and for a pooled attacker (sum or vote of the
ensemble's outputs over the n images), next to one image of n·N pixels
carrying M. The prediction is that the pooled attacker matches the single
larger image.

### 5. `steg pick`: choose the best carrier

Given a directory of candidate images and a payload size, rank them by how
detectable the payload would be in each: capacity, texture (noise residual
energy), and the built-in detectors run on a trial encode. Reuses
`steg/analysis`; a trained model could be shipped later.

Measure: on BOSSbase, P_E of the images `pick` chooses vs randomly chosen
ones at the same payload.

## Making the tool easy to find and to reimplement

### 6. Official test vectors and a format version

A `testdata/vectors/` set of (settings, password, salt, payload, expected
pixel changes) with a small spec of how to check them, so a port to Python or
JS can prove it matches. Ports already happen (see above). This also makes the
missing format version (Known limitations) more pressing; the version must
live inside the encrypted stream so it adds no signature, and decoders try the
known versions in turn.

### 7. Browser decoder (Go to WebAssembly)

A static page: drop an image, type a password, get the payload, all in the
browser and without uploading anything. Puzzle and ARG makers are the
audience that already found the tool. Argon2id at 64 MiB in WASM needs a
check for memory limits and speed on phones.
