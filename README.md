# steg

**steg** is a command-line steganography tool written in Go. It hides an arbitrary file inside a PNG, BMP, or TIFF image by modifying the least-significant bits of selected color channels in a pseudorandom pixel sequence. The number of bits per channel (1–8) and the number of channels (R / R+G / R+G+B) are configurable, trading capacity for visual detectability. The hidden data is encrypted and authenticated, so the carrier image looks near-identical to the original while the payload is unreadable and tamper-evident without the correct password.

> **On-image format change.** The pixel traversal order is now derived from the per-image salt and the password through Argon2id (see [Security design](#security-design)). Images encoded by earlier builds cannot be decoded by this one, and vice versa: decode an older image with the binary that created it. A mismatch fails the same way a wrong password does.

[![Go Reference](https://pkg.go.dev/badge/github.com/pableeee/steg.svg)](https://pkg.go.dev/github.com/pableeee/steg)
[![Test](https://github.com/pableeee/steg/actions/workflows/test.yml/badge.svg)](https://github.com/pableeee/steg/actions/workflows/test.yml)
[![Release](https://github.com/pableeee/steg/actions/workflows/release.yml/badge.svg)](https://github.com/pableeee/steg/actions/workflows/release.yml)

---

## Table of contents

- [Features](#features)
- [Installation](#installation)
- [Usage](#usage)
  - [Supplying the password](#supplying-the-password)
  - [Sender authentication](#sender-authentication)
  - [Decoy layer](#decoy-layer)
  - [JPEG mode for WhatsApp (experimental)](#jpeg-mode-for-whatsapp-experimental)
  - [JPEG mode for a Steam avatar (experimental)](#jpeg-mode-for-a-steam-avatar-experimental)
- [Capacity](#capacity)
- [Performance](#performance)
- [Security design](#security-design)
- [On-image layout](#on-image-layout)
- [Architecture](#architecture)
- [Development](#development)
- [Known limitations](#known-limitations)
- [Steganalysis](#steganalysis)
  - [Trained detector: `stegbench`](#trained-detector-stegbench)
  - [Deniability: decoy only vs decoy + hidden](#deniability-decoy-only-vs-decoy--hidden)
    - [Group-aware attackers](#group-aware-attackers)
- [Next steps](#next-steps)
- [Roadmap](#roadmap)

---

## Features

- **Deniable decoy layer (optional)** — `--decoy-input` hides a second payload under its own password in a disjoint half of the carrier. Each password decodes only its own payload, and the image looks the same as a single-payload `--deniable` image: revealing the decoy password says nothing about a second layer (see [Decoy layer](#decoy-layer) and [ADR-002](docs/adr-002-deniable-layers.md)).
- **Two layouts** — by default one payload is spread over the whole carrier. `--deniable` (implied by `--decoy-input`) uses the grouped layout: after the salt pixels the carrier is split, per image, into two disjoint pixel groups, and both always carry streams of the same size (payload plus random chaff, or decoy plus hidden payload), so a single payload and a decoy are indistinguishable. It costs half the capacity and twice the changed pixels.
- **Authenticated encryption** — AES-128-CTR encryption with HMAC-SHA256; a wrong password returns an error, never garbled data.
- **Deniable sender authentication (optional)** — with your `ssh-ed25519` key, the recipient can check that you wrote the payload (`--from-github you`), but cannot prove it to anyone else, because they could have made the same tag. Third parties cannot forge it. The 16-byte tag hides in the padding: no format change, and without the keys nobody, not even the password holder, can tell it is there (see [Sender authentication](#sender-authentication)).
- **Strong key derivation** — Argon2id (time=2, mem=64 MiB, threads=4) derives independent encryption and MAC keys, the cipher nonce and the pixel-order key from the password and per-image random salt in a single call.
- **Random salt per encode** — `crypto/rand` generates a fresh 16-byte salt on every encode, stored in plaintext at publicly known pixel positions; Argon2id derives all keys and the cipher nonce from the password and this salt, so each encode produces a unique keystream even with the same password and carrier.
- **Keyed pixel traversal** — after the salt pixels, pixels are visited in a Fisher-Yates order driven by ChaCha8 under a key from Argon2id, so recomputing the order for a guessed password costs a full KDF call. With bounded padding only a prefix of this order is written, so the touched pixels are a keyed pseudorandom subset spread over the whole image (see [Security design](#security-design)).
- **Bounded padding** — the payload is padded to a power-of-two bucket of at least 64 bytes (`max(64, nextPowerOfTwo(4 + payload + 16))`, room for an optional sender tag included), not to the whole carrier; pixels past the end of the stream keep their original values. A 31-byte text in a 1024×1536 photo changes 0.0165% of the pixels instead of 87.5%. Payloads whose bucket does not fit fill the carrier as before. The bucket hides the payload size only to within a power of two.
- **LSB matching at 1 bit per channel** — a channel whose low bit must change moves ±1 in a random direction instead of to its pair partner, which removes the signature chi-square and RS analysis look for. The decoder reads the same bits, so images stay compatible both ways. With 2–8 bits per channel the encoder still uses plain replacement.
- **Safe CLI writes** — `encode` refuses transparent carriers, and verifies that the image it wrote decodes back to the payload (and the decoy, if any) before putting it at the output path.
- **Configurable capacity vs. detectability** — `--bits-per-channel` (1–8 LSBs per channel) and `--channels` (1=R, 2=R+G, 3=R+G+B) let you trade off payload capacity against visual impact. At 1 bit/channel no pixel changes by more than ±1.
- **`capacity` command** — prints tables of usable byte capacity for every (channels × bits-per-channel) combination for a given image, for the default and the `--deniable` layout.
- **`test-visual` command** — generates carrier images filled to capacity at every encoding intensity for side-by-side visual comparison.
- **`detect` command** — runs chi-square and RS steganalysis on any image and reports a result per channel and an overall verdict (`NO_ALERT` / `SUSPICIOUS` / `LIKELY_STEGO`, or `INCONCLUSIVE` when no test could run). Both tests look for LSB replacement and do not see LSB matching, so `NO_ALERT` is not evidence of a clean image.
- **`stegbench` benchmark** — measures how detectable LSB replacement, LSB matching and the real encoder are against a trained SPAM + FLD-ensemble detector, as well as chi-square and RS, over a corpus of cover images (see [Trained detector: `stegbench`](#trained-detector-stegbench)).
- **Multiple image formats** — PNG, BMP, and TIFF are supported as both input and output.
- **Parallel mode** — a worker-pool implementation (`-P`) spreads encode/decode across all available CPUs; on large images it is about 2.5–3.7× faster than the sequential path (see [Performance](#performance)).
- **Interoperable modes** — images encoded with the sequential path can be decoded with the parallel path and vice versa, and `decode` finds the layout by itself: no flag says whether an image is grouped, full, or has a decoy.

---

## Installation

### Pre-built binaries

Download the latest binary for your platform from the [Releases](https://github.com/pableeee/steg/releases) page. Releases are tagged `v<YYYYMMDD>-<commit>` and published automatically on every push to `master`.

| Platform | File |
|---|---|
| Linux amd64 | `steg-linux-amd64` |
| Linux arm64 | `steg-linux-arm64` |
| macOS amd64 | `steg-darwin-amd64` |
| macOS arm64 (Apple Silicon) | `steg-darwin-arm64` |
| Windows amd64 | `steg-windows-amd64.exe` |

After downloading, make the binary executable (Linux/macOS):

```bash
chmod +x steg-linux-amd64
sudo mv steg-linux-amd64 /usr/local/bin/steg
```

### Build from source

Requires Go 1.25+.

```bash
go install github.com/pableeee/steg/cmd/steg@latest
```

Or clone and build manually:

```bash
git clone https://github.com/pableeee/steg.git
cd steg
make build        # produces cmd/steg/steg
```

---

## Usage

### Supplying the password

Every command that needs a passphrase resolves it in this order:

1. **`--password` / `-p`** — convenient, but the value is visible to every other
   user on the machine via the process table (`ps aux`) and is written to your
   shell history. Prefer it only in scripts where neither matters.
2. **`STEG_PASSWORD` environment variable** — better for scripting and CI.
3. **Interactive prompt** — used when neither of the above is set and stdin is a
   terminal. `encode` asks for confirmation; `decode` does not.

If no password is available and stdin is not a terminal, the command fails
rather than proceeding with an empty passphrase.

The decoy password of `encode --decoy-input` is resolved the same way from
`--decoy-password`, then `STEG_DECOY_PASSWORD`, then a prompt (with
confirmation). It must differ from the main password.

```bash
steg encode -i carrier.png -f secret.txt -o output.png   # prompts
STEG_PASSWORD="my passphrase" steg decode -i output.png -o recovered.txt
```

### Encode

Hide a file inside a carrier image:

```bash
steg encode -i carrier.png -f secret.txt -o output.png -p "my passphrase"
```

| Flag | Short | Default | Description |
|---|---|---|---|
| `--input_image` | `-i` | required | Carrier image (PNG, BMP, or TIFF) |
| `--input_file` | `-f` | required | File to hide |
| `--output_image` | `-o` | required | Output image; the extension picks the format and must be `.png`, `.bmp`, `.tif` or `.tiff` |
| `--password` | `-p` | prompt | Passphrase; see [Supplying the password](#supplying-the-password) |
| `--bits-per-channel` | `-b` | `1` | Number of LSBs to use per color channel (1–8) |
| `--channels` | `-c` | `3` | Color channels to use: 1=R, 2=R+G, 3=R+G+B |
| `--parallel` | `-P` | off | Use parallel worker pool (see [Performance](#performance)) |
| `--deniable` | | off | Use the grouped layout: the payload goes to one of two pixel groups and the other gets random chaff of the same size, so the image looks like one that also holds a decoy. About half the capacity and twice the changed pixels (see [Decoy layer](#decoy-layer)) |
| `--decoy-input` | | none | Decoy payload, hidden in the other pixel group under its own password; implies `--deniable`. It must be at least as large as the main payload, in padding buckets |
| `--decoy-password` | | prompt | Decoy passphrase; also `STEG_DECOY_PASSWORD` |

What `encode` does, in order:

1. **Checks the output extension.** Anything other than `.png`, `.bmp`, `.tif` or `.tiff` (case-insensitive) is rejected before any other work; a lossy format such as JPEG would destroy the hidden bits.
2. **Checks the carrier.** The carrier is loaded and rejected if any pixel is not fully opaque, whatever the output format:
   ```
   Error: carrier image transparent.png has transparency (non-opaque pixels); hidden data cannot be stored reliably in transparent pixels. Remove the alpha channel first (flatten the image onto an opaque background)
   ```
   Flatten the image onto an opaque background in an image editor (or remove its alpha channel) and try again.
3. **Reads the payload file** (and the decoy file). These checks happen before the password prompt, so an unusable carrier or a missing file fails before you type anything.
4. **Asks for the password** (with confirmation) if it was not supplied another way, then for the decoy password if there is a decoy.
5. **Embeds, then verifies.** A payload larger than the layout's capacity is rejected here; if it does not fit a `--deniable` group but would fit the whole carrier, the error says so. With a decoy, both payloads are verified. The result is written to a temporary file next to the output, decoded through the same code path `steg decode` uses, and compared byte for byte with the payload (and the decoy). Only if they match is the temporary file renamed onto the output path. On any failure nothing is written, and an existing file at the output path is left untouched.

### Decoy layer

```bash
steg encode -i photo.png -f real.txt -o out.png --decoy-input decoy.txt
# prompts for the password of real.txt, then for the decoy password
steg decode -i out.png -o x.txt   # gives real.txt or decoy.txt, depending on the password
```

The image holds two payloads in two disjoint halves of the carrier, each
encrypted, authenticated and ordered under its own password. If you are made
to reveal a password, reveal the decoy's: it decodes to the decoy, and nothing
in the image tells that another payload exists.

This works because a single payload can be written in the same layout, with
`--deniable`:

```bash
steg encode --deniable -i photo.png -f notes.txt -o out.png
```

It sits in one of the two halves, chosen at random, and the other half gets
*chaff*: a stream of random data of the same length, written the same way
under random keys, which no password decodes. A decoy sits in a random half
too, and the hidden payload is padded to the decoy's length. So both halves of
every grouped image carry streams of the same size, and neither the layout nor
the amount written tells "single payload" from "decoy plus hidden payload".

**The default layout is not deniable, and the decoy's layout is visible to
whoever has its password.** A default encode spreads one payload over the
whole carrier, writes no chaff and leaves no room for a second payload.
Someone who decodes your decoy learns that the image is in the grouped layout,
which you had to ask for. The image cannot show whether you asked with
`--deniable` or with `--decoy-input`, but "I never use the grouped layout" is
not available as an answer. If deniability matters to you, use `--deniable`
for your single-payload images too, so that a grouped image is nothing
unusual coming from you.

**The decoy must be at least as large as the real payload**, in padding
buckets (64, 128, 256, … bytes, or the whole half): `encode` refuses a decoy
in a smaller bucket and names the smallest decoy that would do. Whoever has
the decoy password sees the decoy's real length; if the decoy had to be
padded up to the hidden payload's size, its block would be too large for its
length, which would prove the hidden payload exists. A decoy of at least the
hidden payload's size makes the decoy-only and the two-payload images write
the same amount.

The cost of chaff: a single-payload `--deniable` image changes about twice as
many pixels as a default one, which makes it easier to tell from its cover (see
[Steganalysis](#deniability-decoy-only-vs-decoy--hidden)).

What deniability rests on: someone who has the decoy password can compute
exactly which pixels the decoy uses, but the other half looks the same
whether it holds a hidden payload or chaff. Measured on BOSSbase (3,000
images, 512×512, one and three channels, sequential and parallel encoder), a
trained detector tells decoy-only from decoy-plus-hidden images no better
than guessing at every hidden size, even with the decoy password
(see [ADR-002](docs/adr-002-deniable-layers.md#chaff-and-symmetric-layer-sizes)).
What remains detectable is that the image carries *something*, as for any
payload, and at twice the rate.

### Decode

Recover a hidden file from a carrier image:

```bash
steg decode -i output.png -o recovered.txt -p "my passphrase"
```

| Flag | Short | Default | Description |
|---|---|---|---|
| `--input_image` | `-i` | required | Image containing the hidden data |
| `--output_file` | `-o` | required | Path for the recovered file |
| `--password` | `-p` | prompt | Passphrase; see [Supplying the password](#supplying-the-password) |
| `--bits-per-channel` | `-b` | `1` | Must match the value used during encode |
| `--channels` | `-c` | `3` | Must match the value used during encode |
| `--parallel` | `-P` | off | Use parallel worker pool (faster on large images) |

`decode` has no layout flag: it derives the keys once (one Argon2id call) and tries the two pixel groups and then the full layout; the HMAC tag tells which one holds the payload for this password. Images written by earlier builds (full layout) decode as before.

The output file is created only after the payload has been decoded and authenticated, so a wrong password leaves nothing behind and an existing file at that path is left untouched. The recovered file is written to a temporary file with mode `0600` (owner read/write only, subject to your umask) and renamed into place, so it is never left half-written and never world-readable; an existing file it replaces also ends up `0600`. If the output path is a symlink, device or FIFO (for example `-o /dev/stdout`), the data is written through it in place instead.

A missing required flag prints the command's usage; any other error (wrong password, unreadable file) prints only the error.

### Sender authentication

Optional. With `ssh-ed25519` keys, `encode` adds a tag that tells the recipient who wrote the payload:

```bash
# Alice, to Bob (Bob's single ed25519 key, from GitHub or from a file):
steg encode -i carrier.png -f secret.txt -o output.png --auth-key ~/.ssh/id_ed25519 --to-github bob
steg encode -i carrier.png -f secret.txt -o output.png --auth-key ~/.ssh/id_ed25519 --to bob.pub

# Bob checks it came from Alice:
steg decode -i output.png -o secret.txt --auth-key ~/.ssh/id_ed25519 --from-github alice
# stderr: authenticated: from github.com/alice (ssh-ed25519 SHA256:…)
```

| Flag | Command | Description |
|---|---|---|
| `--auth-key FILE` | encode, decode | Your `ssh-ed25519` private key (OpenSSH format). An encrypted key's passphrase comes from `STEG_SSH_PASSPHRASE` or a prompt; `ssh-agent` cannot be used, because it only signs |
| `--to FILE` / `--to-github USER` | encode | The recipient's public key. Must resolve to exactly one `ssh-ed25519` key; for a GitHub user with several, save the one to use and pass it with `--to` |
| `--from FILE` / `--from-github USER` | decode | The possible senders' public keys (`authorized_keys` format, or `https://github.com/USER.keys`); any one matching verifies. Keys of other types are skipped |
| `--allow-unverified` | decode | Write the payload even when the tag does not verify, with a warning |

What it proves, and to whom:

- **The recipient** learns that the payload was written by the holder of the sender key, for them, in this image.
- **Nobody else**: the tag is computed from a Diffie-Hellman secret both sides share, so the recipient could have produced it too. Handing the image and the keys to a third party proves nothing about the author, which is the point. A signature would be transferable proof, and anyone who decoded a signed payload could re-embed it elsewhere as yours.
- **Third parties cannot forge** a tag without one of the two private keys.

A requested check that fails (no tag, another sender, or a payload for another recipient; these are indistinguishable on purpose) is an error and nothing is written, unless `--allow-unverified`. Without `--auth-key`, `decode` does not look for a tag at all and cannot tell whether one is there. The tag works in every layout (default, `--deniable`); with `--decoy-input` it goes on the main (hidden) payload only, never on the decoy. A tag costs 16 bytes of capacity. Every padded block keeps room for a tag, signed or not, so the block length the password holder sees is the same either way: payloads of up to 44 bytes stay in the smallest padding bucket. Design and threat model: [docs/adr-003-deniable-sender-auth.md](docs/adr-003-deniable-sender-auth.md).

### Capacity

Show usable byte capacity for every (channels × bits-per-channel) combination:

```bash
steg capacity -i carrier.png
```

```
photo.png — 1024 × 1536 px

Default layout: one payload over the whole carrier
                            1 bits/ch      2 bits/ch      4 bits/ch      8 bits/ch
  1 channel  (R)            191.95 KB      383.95 KB      767.95 KB        1.50 MB
  2 channels (R+G)          383.95 KB      767.95 KB        1.50 MB        3.00 MB
  3 channels (R+G+B)        575.95 KB        1.12 MB        2.25 MB        4.50 MB

--deniable layout: per payload, the same for the main payload and a decoy
                            1 bits/ch      2 bits/ch      4 bits/ch      8 bits/ch
  1 channel  (R)             95.95 KB      191.95 KB      383.95 KB      767.95 KB
  2 channels (R+G)          191.95 KB      383.95 KB      767.95 KB        1.50 MB
  3 channels (R+G+B)        287.95 KB      575.95 KB        1.12 MB        2.25 MB

Overhead: default 56 B (16 plaintext-salt + 4 container-length + 4 real-length + 32 HMAC); --deniable 40 B per payload (4 + 4 + 32) plus a shared 16-byte salt.
```

### Test Visual

Generate carrier images filled to capacity at every intensity for side-by-side comparison:

```bash
steg test-visual -i carrier.png -o ./visual/ -p "mypass"
```

Writes up to 12 PNGs (`visual_ch{1-3}_b{1,2,4,8}.png`) into the output directory. Each is filled in the full layout, so every pixel carries data. Like `encode`, it rejects carriers with transparent pixels.

### Detect

Run steganalysis on an image to check for LSB steganography:

```bash
steg detect -i image.png
```

| Flag | Short | Description |
|---|---|---|
| `--input_image` | `-i` | Image to analyse (PNG, BMP, TIFF) |

Example output for a 1024×1536 photograph before encoding (the numbers were recorded with an earlier build, which printed `CLEAN` where the current one prints `NO_ALERT`):

```
Chi-square analysis (p-value > 0.05 = suspicious):
  R: χ²=454.94      df=127  p=0.0000  [NO_ALERT]
  G: χ²=1583.51     df=115  p=0.0000  [NO_ALERT]
  B: χ²=2274.04     df=80   p=0.0000  [NO_ALERT]

RS analysis (asymmetry < -0.02 = suspicious):
  R: Rm=0.5196  Sm=0.4804  R-m=0.5241  S-m=0.4759  asymmetry=-0.0045  [NO_ALERT]
  G: Rm=0.5206  Sm=0.4794  R-m=0.5223  S-m=0.4777  asymmetry=-0.0017  [NO_ALERT]
  B: Rm=0.5191  Sm=0.4809  R-m=0.5246  S-m=0.4754  asymmetry=-0.0055  [NO_ALERT]

Verdict: NO_ALERT (6 of 6 tests applicable)
Both tests look for LSB replacement. They do not see LSB matching (steg's own output at 1 bit per channel): NO_ALERT is not evidence of a clean image.
```

The same photograph after a default encode (3 channels, 1 bit/channel) of a 31-byte text file, recorded with the earlier 4 KiB padding floor, when about 0.6% of the pixels changed. The current encoder writes a 64-byte block, so only 260 pixels (0.0165%) change, each channel by at most ±1, and the verdict is still `NO_ALERT`:

```
Chi-square analysis (p-value > 0.05 = suspicious):
  R: χ²=453.74      df=127  p=0.0000  [NO_ALERT]
  G: χ²=1595.36     df=115  p=0.0000  [NO_ALERT]
  B: χ²=2263.58     df=80   p=0.0000  [NO_ALERT]

RS analysis (asymmetry < -0.02 = suspicious):
  R: Rm=0.5195  Sm=0.4805  R-m=0.5242  S-m=0.4758  asymmetry=-0.0046  [NO_ALERT]
  G: Rm=0.5205  Sm=0.4795  R-m=0.5222  S-m=0.4778  asymmetry=-0.0017  [NO_ALERT]
  B: Rm=0.5191  Sm=0.4809  R-m=0.5245  S-m=0.4755  asymmetry=-0.0054  [NO_ALERT]

Verdict: NO_ALERT (6 of 6 tests applicable)
Both tests look for LSB replacement. They do not see LSB matching (steg's own output at 1 bit per channel): NO_ALERT is not evidence of a clean image.
```

The ±1 directions are random, so the numbers vary slightly from one encode to the next. The previous encoder (LSB replacement, padding to the full carrier) and the current one on the same photograph:

| Encoder | Payload | Pixels changed | chi-square p (R/G/B) | RS asymmetry (R/G/B) | Verdict |
|---|---|---|---|---|---|
| previous | 31 B | 87.5% | 0.4973 / 0.2542 / 0.5285 | −0.0444 / −0.0445 / −0.0443 | `LIKELY_STEGO` |
| previous | 589,768 B (full) | 87.5% | 0.6226 / 0.1330 / 0.9523 | −0.0432 / −0.0426 / −0.0431 | `LIKELY_STEGO` |
| current | 31 B | 0.0165% | 0.0000 / 0.0000 / 0.0000 ¹ | −0.0047 / −0.0014 / −0.0057 ¹ | `NO_ALERT` |
| current | 100,000 B | 19.4% | 0.0000 / 0.0000 / 0.0000 | −0.0041 / −0.0017 / −0.0053 | `NO_ALERT` |
| current | 589,768 B (full) | 87.6% | 0.0000 / 0.0000 / 0.0000 | −0.0014 / +0.0014 / −0.0015 | `NO_ALERT` |
| current, `-b 2` ¹ | 31 B | 0.35% | 0.0000 / 0.0000 / 0.0000 | −0.0046 / −0.0020 / −0.0056 | `NO_ALERT` |

¹ Measured with the earlier 4 KiB padding floor (the 31 B row then changed 0.62% of the pixels); not re-measured with the 64-byte floor, under which fewer pixels change.

A `NO_ALERT` verdict means these two tests found nothing, not that the image is clean or undetectable: both look for LSB replacement and do not see the LSB matching this tool uses at 1 bit per channel; see [Steganalysis](#steganalysis). A test that cannot run on a channel prints `N/A` and is left out of the count; if none can run the verdict is `INCONCLUSIVE`. With 2 or more bits per channel the encoder still uses replacement, so a large payload at `-b 2` or above is flagged.

### Example

```bash
# Hide a document with default settings (3 channels, 1 bit/channel)
steg encode -i photo.png -f report.pdf -o photo_steg.png -p "hunter2"

# Recover it
steg decode -i photo_steg.png -o report_recovered.pdf -p "hunter2"

# Use 2 channels and 2 bits/channel for more capacity
steg encode -c 2 -b 2 -i photo.png -f archive.tar.gz -o out.png -p "hunter2"
steg decode -c 2 -b 2 -i out.png -o archive.tar.gz -p "hunter2"

# Add a decoy: each password decodes its own payload
steg encode -i photo.png -f real.txt -o out.png --decoy-input decoy.txt

# A single payload that looks like it might have a decoy next to it
steg encode --deniable -i photo.png -f notes.txt -o out.png -p "hunter2"

# Use parallel mode for large images
steg encode -P -i 4k_photo.png -f big_archive.tar.gz -o out.png -p "hunter2"

# Encode into a BMP carrier; decode back
steg encode -i photo.bmp -f secret.txt -o out.bmp -p "hunter2"
steg decode -i out.bmp -o recovered.txt -p "hunter2"

# Check capacity before encoding
steg capacity -i photo.png

# Analyse an image for signs of LSB steganography
steg detect -i photo.png
steg detect -i suspected_steg.png
```

### JPEG mode for WhatsApp (experimental)

WhatsApp re-encodes every photo, which destroys a PNG payload.
`--channel whatsapp` writes a JPEG instead, with the payload in low-frequency
luma DCT coefficients and Reed-Solomon error correction (one shortened
codeword for short messages, RS(255, 143) codewords for longer ones), so
that it survives the iPhone recipe (≤ 1280 px, quality 75, 4:2:0).

```bash
steg capacity -i photo.jpg                                    # JPEG input: JPEG mode estimate
steg encode --channel whatsapp -i photo.jpg -f msg.txt -o send.jpg
# send send.jpg as a photo; on the other side:
steg decode -i received.jpeg -o msg.txt                       # a JPEG input is read in this mode
```

- **The input is prepared first.** The EXIF orientation is applied, the
  photo is scaled to ≤ 1280 px and encoded at quality 75 with one
  simulated channel pass. Pixel values are not touched (earlier versions
  mapped them to 8..247, which a simple histogram test spots); blocks that
  clip to black or white are skipped by both sides instead.
- **`--prepared` skips preparation.** It reuses a JPEG that was already
  prepared.
- **Capacity is small.** A very dark photo may hold only one short codeword
  (up to 84 bytes); typical photos hold roughly 1-4 KB (up to 3968 bytes
  at 1280 px). Photos with
  large near-black, near-white or saturated areas lose the most. On the
  darkest ones some passwords may still find no usable layout ("too few
  usable coefficients"): try another password or another photo.
- **Short messages are cheap.** A message of up to 84 bytes goes into one
  shortened Reed-Solomon codeword sized to it: 4 size buckets (up to 4,
  28, 60 and 84 bytes), about 320, 460, 700 and 860 changed coefficients.
  The bucket also hides the exact length. Longer messages use full
  codewords, about 1,000 changes per 143 bytes.
- **Some photos cannot carry anything.** On a photo whose textured areas
  border near-black or near-white ones, the changes can make blocks clip,
  and the encoder fails with a clear error. `steg capacity` checks this
  with trial encodes and reports "no reliable capacity" for such photos.
  On the 10,000 BOSSbase test images (512 px, so smaller than a real
  photo) 232 had no capacity before the fallback for dark photos; about a
  quarter of those now take a short message.
- **It is easy to detect.** Against a trained detector (DCTR features, FLD
  ensemble, BOSSbase 512×512 grayscale, measured on the Python prototype
  with the v1 format, where every payload wrote a whole codeword of about
  1,000 changes), even a 1-byte payload is found with an error rate P_E of
  0.076 (0.5 = guessing); 25% of capacity gives 0.011 and 50% or more about
  0.001. Per change the scheme is as detectable as nsF5, so the cost is the
  number of changes. Short codewords cut a 1-byte message from about 1,000
  to about 320 changes. The current format (v3), measured end to end on
  the same images: P_E 0.24 for 1 byte, 0.07 at 10% of capacity (67
  bytes), 0.03 at 25% (169 bytes). Since v3 the carrier's pixel range is
  left alone, which removes a simple histogram tell (P_E 0.19 with no
  payload at all; 0.50 now).
  The copy the recipient gets is as detectable as the one sent (measured
  on the first prototype only; the current figures score the image as
  sent). At 1280 px
  the same payload is spread over about 6× more coefficients, so short
  messages should be harder to detect (extrapolated, not measured).
  Details: ADR-004, "Detectability".
- **What it does not have.** No deniable layers and no sender
  authentication.
- **Tested against the real channel.** Recorded channel changes (the
  coefficient differences between files as sent and as received, for
  mapped and unmapped carriers), replayed on new encodes at 1 byte, 28,
  60, 84 bytes and a longer message (20 passwords each), decode every time
  (`stegjpeg/replay_test.go`; ADR-004). Images of the current format (v3)
  were also checked on real sends and decoded, the worst codeword using
  7-21% of its error-correction budget. Images of the earlier formats
  (v1, v2) no longer decode.

Format, threat model and the reason there is no public salt:
[`docs/adr-004-jpeg-channel.md`](docs/adr-004-jpeg-channel.md).

### JPEG mode for a Steam avatar (experimental)

Steam re-encodes every profile avatar to a 184×184 JPEG (quality 90,
4:4:4). `--channel steam` writes an avatar whose payload survives that:

```bash
steg capacity --channel steam -i picture.png                  # 6,458 bytes, for any picture
steg encode --channel steam -i picture.png -f file.bin -o avatar.jpg
# upload avatar.jpg as the profile avatar; anyone can then fetch it:
#   https://steamcommunity.com/profiles/<id>/?xml=1  ->  <avatarFull> ..._full.jpg
steg decode -i downloaded_full.jpg -o file.bin                # recognised by its size and tables
```

- **The picture is prepared first.** Centre crop to a square, 184×184,
  pixel range mapped to 12..243 (so that the changes do not clip, which is
  what Steam's re-encoding would otherwise damage), quality 90.
  `--prepared` reuses a JPEG that already has that form.
- **Capacity is 6,458 bytes**, whatever the picture and the password: the
  bits are the parities of the 70,357 high-frequency coefficients that
  Steam's pass leaves nearly untouched, under RS(255, 191).
- **`encode` checks for clipping damage.** It simulates Steam's
  re-encoding and refuses an image whose simulated copy does not decode or
  needs more than half of the total error correction. The simulation does
  not model the rest of Steam's encoder. That can happen with a payload near the limit on a picture with
  large saturated or pure black and white areas.
- **It is not hidden from anyone who looks.** The carrier's histogram and
  coefficient parities give it away; only the password protects the
  content. No deniable layers, no sender authentication.
- **Tested on real uploads.**
  Only the `_full.jpg` avatar works; the smaller sizes are resampled.

Measurements and format: ADR-004, "Steam avatar channel".

---

## Capacity

The usable payload capacity depends on the image dimensions, the chosen `--channels` / `--bits-per-channel` settings and the layout. With bpp = channels × bitsPerChannel and k = ⌈128 / bpp⌉ salt pixels:

```
default:                  max(0, floor( width × height × bpp / 8 ) − 56)  bytes
--deniable, per payload:  max(0, floor( floor((width × height − k) / 2) × bpp / 8 ) − 40)  bytes
```

The default (full) layout spends 56 bytes on the 16-byte salt, the 4-byte encrypted container length, the 4-byte encrypted real-length prefix and the 32-byte encrypted HMAC tag. In the grouped layout (`--deniable`, `--decoy-input`) each payload, the main one and the decoy if any, gets one of two pixel groups; both get the capacity of the smaller group. Its 40-byte overhead per payload is the same fields without the salt, which sits outside the groups and is shared.

Default settings (3 channels, 1 bit/channel):

| Image size | Pixels | Max payload (`--deniable`) | Max payload (default) |
|---|---|---|---|
| 100 × 100 | 10,000 | 1,826 B (~1.8 KB) | 3,694 B (~3.6 KB) |
| 500 × 500 | 250,000 | 46,826 B (~45.7 KB) | 93,694 B (~91.5 KB) |
| 1920 × 1080 (FHD) | 2,073,600 | 388,751 B (~380 KB) | 777,544 B (~759 KB) |
| 3840 × 2160 (4K) | 8,294,400 | 1,555,151 B (~1.48 MB) | 3,110,344 B (~2.97 MB) |

Use `steg capacity -i <image>` to print a full table for all (channels × bits-per-channel) combinations at once. If the payload exceeds the layout's capacity, encode returns an error.

---

## Performance

Benchmarks run on an AMD Ryzen 9 9950X3D (32 logical cores, Go 1.25, `GOMAXPROCS=32`). Key-derivation time (Argon2id, ~17 ms) dominates at small sizes.

Each size runs in both layouts. A grouped payload can use only one of the two halves of the carrier, so it gets half the full-layout payload, filling about the same fraction of what its layout holds.

| Image | Layout | Payload | Encode seq | Encode par | Decode seq | Decode par |
|---|---|---|---|---|---|---|
| 100 × 100 | grouped | 512 B | 18.7 ms | 18.6 ms | 17.9 ms | 17.4 ms |
| 100 × 100 | full | 1 KB | 17.3 ms | 18.2 ms | 17.5 ms | 17.5 ms |
| 500 × 500 | grouped | 25 KB | 20.5 ms | 19.3 ms | 20.7 ms | 19.3 ms |
| 500 × 500 | full | 50 KB | 22.4 ms | 19.7 ms | 22.7 ms | 19.9 ms |
| 2000 × 2000 | grouped | 250 KB | 67 ms | 45 ms | 62 ms | 38 ms |
| 2000 × 2000 | full | 500 KB | 77 ms | 41 ms | 93 ms | 54 ms |
| 3840 × 2160 (4K) | grouped | 1 MB | 326 ms | 130 ms | 295 ms | 103 ms |
| 3840 × 2160 (4K) | full | 2 MB | 542 ms | 145 ms | 563 ms | 185 ms |

Medians of 8 interleaved runs (`-benchtime 10x`), on an otherwise idle machine. Both directions scale with `-P` on large images. What remains serial is Argon2id and the Fisher-Yates shuffles that build the pixel order; both are fixed by the format, but the code runs only the part of each shuffle a stream reaches. A Fisher-Yates step i only touches position i and a later one, so after t steps the first t positions are final: the encoder shuffles only as many pixels as its container covers, and the decoder first shuffles only the pixels of the 4-byte length field and continues only if the length is plausible (`cursors.Shuffler`). The grouped layout adds the public partition of the carrier, which depends only on the salt and runs concurrently with Argon2id; it needs half its steps for group 0 and all of them for group 1, and the encoder picks the group at random, which is why grouped times vary more between runs. At 2000 × 2000 grouped parallel encode is still a few milliseconds slower than full (45 vs 41 ms) although it writes half the bits: for a payload in group 1 the whole partition (about 20 ms for 4M pixels) outlasts Argon2id (about 17 ms). At 4K grouped is faster in every column. Decode does not know the layout and tries group 0, group 1, then full. A wrong try now costs only the shuffle of a few pixels and one decrypted length, plus, for the second try, the rest of the partition, so a full-layout image remains decode's worst case but no longer pays for two group shuffles (185 ms vs 145 ms encode at 4K in parallel; it was about twice its encode time before). The cursor reads and writes the image's pixel bytes directly, and parallel workers own disjoint, pixel-aligned ranges of the order, so they need no lock.

Run the benchmarks yourself:

```bash
go test ./steg/ -run '^$' -bench=BenchmarkEncodeBySize -benchtime=3s -benchmem
go test ./steg/ -run '^$' -bench=BenchmarkDecodeBySize -benchtime=3s -benchmem
```

---

## Security design

### Cryptographic components

| Component | Algorithm | Notes |
|---|---|---|
| Salt pixel positions | ChaCha8 under a fixed public key (SHA-256 of `"github.com/pableeee/steg/v2 salt positions"`) | Public by design: the first k = ⌈128 / bits-per-pixel⌉ pixels of the order depend only on image size and settings |
| Per-image salt | `crypto/rand` (16 bytes) | Stored in plaintext at stream bits 0–127, in the salt pixels; unique per encode |
| Key derivation | Argon2id | time=2, mem=64 MiB, threads=4, 84-byte output; keyed with password + salt |
| Encryption key | KDF output bytes 0–15 | 16-byte AES-128 key |
| MAC key | KDF output bytes 16–47 | 32-byte HMAC-SHA256 key |
| Payload nonce | KDF output bytes 48–51 | 4-byte AES-CTR nonce; unique per encode via random salt |
| Order key | KDF output bytes 52–83 | 32-byte ChaCha8 key that orders the payload's pixels: the rest of the carrier (full layout) or the payload's group (grouped layout) |
| Pixel groups | ChaCha8 under SHA-256(`"github.com/pableeee/steg/v3 pixel groups"` ‖ salt) | Public by design: splits the pixels after the salt into two halves, differently for every image |
| Stream cipher | AES-128-CTR | Custom bit-addressable CTR; seekable keystream |
| Authentication | HMAC-SHA256 | Keyed with independent MAC key; constant-time comparison |
| Sender tag (optional) | X25519 + HKDF-SHA256 + HMAC-SHA256, truncated to 16 bytes | `ssh-ed25519` keys converted to X25519; HKDF salt = image salt, info = domain ‖ sender key ‖ recipient key; stored at the start of the padding |

### Threat model

- **Confidentiality** — AES-128-CTR with a strong KDF-derived key. An attacker without the password sees only pseudorandom bits across a pseudorandomly-ordered set of pixels.
- **Integrity / authentication** — HMAC-SHA256 over the plaintext padded block (real-length prefix, payload and padding), encrypted alongside it. A wrong password or any bit-flip in the encrypted region produces a MAC failure; no plaintext is returned.
- **Sender authentication (optional)** — the tag proves authorship to the recipient only (deniable authentication, as in NaCl `crypto_box`), never to a third party. Whoever steals the recipient's private key can forge tags the recipient accepts (key-compromise impersonation), and a later leak of either key lets the holder forge tags between that pair (no forward secrecy). The password, not the SSH keys, protects confidentiality.
- **Resistance to brute force** — Argon2id with 64 MiB memory requirement makes offline dictionary attacks expensive, even on GPU hardware.
- **Keystream uniqueness** — A fresh `crypto/rand` 16-byte salt is generated on every encode and stored in plaintext in the image header. Argon2id derives the cipher nonce from the password and this salt, so each encode produces a unique payload keystream even when the same password and carrier are reused.
- **Pixel order** — The salt has to be found before any key exists, so the salt pixel positions are public by design: anyone can compute them from the image size and settings. Everything after them is placed by a Fisher-Yates shuffle keyed with Argon2id output, so recomputing the order for a guessed password costs a full KDF call (previously the order came from SHA-256 of the password, which made guesses cheap). With bounded padding the encoder writes only the stream prefix up to the end of the tag, so the pixels it touches are a pseudorandom subset spread over the whole image, and which subset depends on Argon2id output. Without the password an attacker cannot single out the pixels that carry data, only estimate how many there are. When the payload fills the carrier every pixel carries data and the order hides nothing about *where* it is.
- **Deniability** (`--deniable`, `--decoy-input`) — in the grouped layout every image writes two streams of equal length into two disjoint pixel groups: payload plus chaff, or decoy plus hidden payload (padded to the decoy's length). An adversary given the decoy password can decode the decoy and compute which pixels it uses, but nothing in the format, the group choice, the layout or the amount written distinguishes "decoy plus hidden payload" from "single payload". Measured on BOSSbase, a whole-image detector, one that compares the public groups and one that holds the decoy password are all at P_E ≈ 0.50 for hidden payloads from 60 bytes to a whole group (see [ADR-002](docs/adr-002-deniable-layers.md#chaff-and-symmetric-layer-sizes)). The price: the decoy must be at least as large as the hidden payload, a single payload is detected against its cover like one of twice the rate, and whoever decodes the decoy sees that the image is in the grouped layout, which is not the default.
- **Payload size** — padding to a power-of-two bucket hides the size only to within about a factor of two. Every block holds the 4-byte length, the payload and room for a 16-byte sender tag, so the 64-byte floor block takes payloads of up to 44 bytes and the next blocks up to 108, 236, 492, 1,004, 2,028, 4,076, … bytes: a 31-byte and a 44-byte payload look the same, a 45-byte one does not; so do a 3,000-byte and a 4,000-byte one, but not a 5,000-byte one. With the 64-byte floor the blocks are 64, 128, 256, … bytes, so below 4 KiB sizes are distinguishable in finer steps than when an earlier build padded everything up to 4,092 bytes to one 4 KiB block. The bucket length is encrypted, so reading it needs the password, but the number of changed pixels grows with the bucket, so a steganalyst who can estimate the embedding rate learns roughly which bucket was used. The previous full-carrier padding hid the size completely, at the cost of maximal disturbance.

### What steg does not protect against

- An attacker who has the original carrier can compare it pixel by pixel with the steg image and see exactly which pixels changed, and from their number the approximate payload bucket. In the grouped layout such an attacker, given the decoy password, also sees changes outside the decoy's pixels. Every grouped image has them, as many as the decoy's own stream writes (a single payload's other group gets chaff of the same length), so they show the layout, not a second payload.
- A default image offers no deniability: its payload's order spans the whole carrier, so there is no room for another.
- Steganalysis beyond chi-square and RS. At 1 bit per channel LSB matching defeats both tests in `steg detect`, but a trained detector does not need them: on never-compressed grayscale images the SPAM + FLD ensemble in `steg/analysis` tells LSB-matching stegos at 0.1 bits per pixel from covers with an average error of 16% (P_E ≈ 0.16; 50% would be guessing), and stronger modern detectors exist (see [Trained detector: `stegbench`](#trained-detector-stegbench)). At 2–8 bits per channel the encoder uses replacement, which the built-in tests catch at high embedding rates.

---

## On-image layout

There are two layouts, and nothing in an image records which one it uses. Both start with the same 128-bit plaintext salt in the same public salt pixels.

- **Full** (the default, `steg.Encode`): one stream over the whole carrier, described first.
- **Grouped** (`--deniable`, `--decoy-input`; `steg.EncodeDeniable`, `steg.EncodeLayers`): the pixels after the salt pixels are split into two groups (below); each payload is a stream of its own over one group, starting at bit 0 of that group, so it never shares a pixel with the salt or the other group.

### Full layout

The hidden data is one bit stream. Stream bit `b` lives in pixel `order[b / bitsPerPixel]`; within a pixel the bits run through the active channels in the order R, G, B, and within each channel through its N low bits from the most significant of them down. The stream layout is:

```
Bit offset           Size        Cipher                  Field
────────────────────────────────────────────────────────────────────────────────
0                    128 bits    none (plaintext)        Per-encode random salt
128                  32 bits     AES-128-CTR (payload)   Container length (uint32, LE)
160                  32 bits     AES-128-CTR (payload)   Real payload length (uint32, LE)
192                  N×8 bits    AES-128-CTR (payload)   Real payload bytes
192 + N×8            P×8 bits    AES-128-CTR (payload)   Random padding (to the bucket size); with
                                                         sender authentication its first 16 bytes
                                                         are the sender tag
192 + (N+P)×8        256 bits    AES-128-CTR (payload)   HMAC-SHA256 tag
                                                         (stream ends here; later pixels untouched)
```

The padded block (real length + payload + padding, `4 + N + P` bytes) is `max(64, nextPowerOfTwo(4 + N + 16))` bytes (`steg.MinPaddedBlock` = 64; the 16 bytes are room for a sender tag, reserved whether or not the payload is signed), or `capacity + 4` bytes when that bucket does not fit the carrier, in which case the stream fills the carrier exactly. A single AES-128-CTR payload cipher (`AES-CTR(encKey, payloadNonce)`) encrypts everything from bit 128 onward. The 16-byte `randomSalt` at bits 0–127 is stored in plaintext — an attacker who sees it still cannot derive any keys without the password. Argon2id takes the password and `randomSalt` and produces all key material (encKey, macKey, payloadNonce, orderKey) in a single call, so no bootstrap cipher is needed.

The decoder accepts any container length up to `capacity + 4`, so images written by the previous full-carrier encoder decode with this build and vice versa; bounded padding, LSB matching and lowering the floor from 4096 to 64 bytes did not change the format.

The pixel order (`cursors/order.go`) is built in two parts of one Fisher-Yates shuffle over all pixels:

1. **Public prefix.** The first k = ⌈128 / bitsPerPixel⌉ steps are driven by ChaCha8 under a fixed public key. These k pixels hold the salt (the last of them may also hold the first encrypted bits).
2. **Secret suffix.** After the salt is written (encode) or read (decode) and Argon2id has run, the remaining steps are driven by ChaCha8 under `orderKey`.

Both the sequential and the parallel paths get the order from `prepareEncode` / `prepareDecode` in `steg/steg.go`. The exact algorithm, including the bounded random draw, is in [docs/TECHNICAL_SPEC.md](docs/TECHNICAL_SPEC.md).

### Grouped layout

After the salt is written or read (stream bits 0–127, in the k public salt pixels, exactly as above):

1. **Public partition.** The order's remaining positions are shuffled with Fisher-Yates under ChaCha8 keyed by SHA-256(`"github.com/pableeee/steg/v3 pixel groups"` ‖ salt) and cut in the middle: group 0 is the first ⌊r/2⌋ pixels, group 1 the other ⌈r/2⌉, for r = pixels − k (`cursors.PixelGroups`). Anyone who reads the salt can compute it.
2. **Secret order within a group.** Each payload's group is shuffled again with Fisher-Yates under ChaCha8 keyed by that payload's `orderKey` (`cursors.ShuffleGroup`).
3. **Stream.** Each payload is its own stream over its group's order, with the same fields as the full layout minus the salt, starting at bit 0: container length (32 bits), real length (32 bits), payload, padding, HMAC tag. Padding follows the same buckets, bounded by the group's capacity. The cipher keystream starts at bit 0 of the group stream.

A single payload goes to a group chosen at random; with a decoy, the decoy goes to a random group and the hidden payload to the other. Both payloads share the salt and derive their keys from it with their own passwords.

The decoder reads the salt, runs Argon2id once, and tries group 0, group 1 and then the full layout; only the right one passes the HMAC check. `TestPixelGroupsGolden` pins the partition and the group order, and `steg/testdata/v3_32x32_3ch_1bit_layers.rgba` is a two-payload fixture.

---

## Architecture

```
┌─────────────────────────────────────────────────┐
│  cmd/steg  (Cobra CLI, PNG/BMP/TIFF I/O,        │
│  transparency check, verify-after-write)        │
└──────────────────┬──────────────────────────────┘
                   │ draw.Image + password
┌──────────────────▼──────────────────────────────┐
│  steg.Encode / EncodeDeniable / EncodeLayers /  │
│  Decode (+ parallel variants)  (orchestration)  │
│  prepareSalt: public order → salt → Argon2id →  │
│  keys → full order (default) or group order     │
└──────┬────────────────────────────┬─────────────┘
       │ pixel order                │ encKey, nonce
┌──────▼────────────┐   ┌───────────▼─────────────┐
│  order.go         │   │  cipher.NewCipher       │
│  ChaCha8 shuffle  │   │  AES-128-CTR, seekable  │
│  RNGCursor        │   │  bit/byte-level XOR     │
│  direct Pix I/O   │   │                         │
└──────┬────────────┘   └───────────┬─────────────┘
       │ Cursor                     │ StreamCipherBlock
┌──────▼────────────────────────────▼─────────────┐
│  CipherMiddleware  (encrypt/decrypt per byte)   │
└──────┬──────────────────────────────────────────┘
       │ Cursor (ReadByte / WriteByte)
┌──────▼──────────────────────────────────────────┐
│  CursorAdapter  (Cursor → io.ReadWriteSeeker)   │
└──────┬──────────────────────────────────────────┘
       │ io.ReadWriteSeeker + hash.Hash
┌──────▼──────────────────────────────────────────┐
│  container.WritePayload / ReadPayload           │
│  [4B length][payload][32B HMAC tag]             │
└─────────────────────────────────────────────────┘
```

### Package responsibilities

| Package | Responsibility |
|---|---|
| `cmd/steg` | Cobra CLI; PNG/BMP/TIFF file I/O; transparency check; verify-after-write; `encode`, `decode`, `capacity`, `test-visual`, and `detect` subcommands |
| `steg` | Encode/decode orchestration for the full (default) and grouped (`--deniable`, decoy) layouts (plus the `*Auth` variants for the optional sender tag, `auth.go`); carrier and settings validation; salt handling and Argon2id key derivation (`prepareSalt`, `prepareEncode` / `prepareDecode` for the full layout); layout trial on decode; capacity (`DeniableCapacityBytes` grouped, `CapacityBytes`); parallel worker pool |
| `sshkey` | `ssh-ed25519` keys for sender authentication: private key parsing (encrypted keys via a passphrase callback), `authorized_keys` and `https://github.com/USER.keys` parsing, Ed25519 → X25519 conversion, fingerprints |
| `steg/container` | Payload framing (length prefix + HMAC tag); constant-time tag verification |
| `cursors` | `order.go` (pixel order: public ChaCha8 prefix for the salt, keyed suffix, public salt-keyed group partition and keyed order within a group — format-defining), `RNGCursor` (bit↔pixel mapping over a given order; reads and writes the `Pix` bytes of `*image.RGBA` / `*image.NRGBA` directly), `CursorAdapter` (byte↔bit bridge), `CipherMiddleware` (transparent encrypt/decrypt) |
| `cipher` | AES-128 CTR stream cipher; bit- and byte-addressable keystream; seekable |
| `steg/analysis` | Chi-square and RS steganalysis detectors (`Analyze()` returns the combined verdict `steg detect` prints); second-order SPAM features (`SPAM`) and a trained Fisher-linear-discriminant ensemble (`TrainEnsemble`, `Ensemble.Predict` / `Votes`), with a plain-Go Cholesky solver |
| `cmd/stegbench` | Steganalysis benchmark: embeds into a corpus of covers (simulated replacement and matching, or the real encoder), trains and tests the SPAM ensemble, and reports P_E with chi-square and RS flag rates |
| `mocks` | Auto-generated gomock mocks for `Cursor` and `StreamCipherBlock` interfaces |
| `testutil` | `MemReadWriteSeeker` in-memory helper for tests |

---

## Development

### Prerequisites

- Go 1.25+
- `make`

### Commands

```bash
# Build the CLI binary
make build

# Install the binary to $GOPATH/bin (or $GOBIN)
make install

# Run all tests
make test

# Vet hand-written packages (generated mocks are excluded)
make vet

# Run tests with the race detector
go test -race ./steg/

# Run a single test
go test ./steg/ -run TestEncodeRoundTrip

# Regenerate mocks (after editing cipher/cipher.go or cursors/cursor.go interfaces)
make mocks

# Run benchmarks
go test ./steg/ -bench=BenchmarkEncodeBySize -benchtime=3s -benchmem
go test ./steg/ -bench=BenchmarkDecodeBySize -benchtime=3s -benchmem
```

### Project layout

```
.
├── cipher/          # AES-128-CTR stream cipher
├── cmd/
│   ├── steg/        # CLI entry point (Cobra)
│   ├── attack1/     # Steganalysis report over one or more images (built on steg/analysis)
│   ├── attack4/     # Dictionary attack using the real decode path as password oracle
│   └── stegbench/   # Steganalysis benchmark: SPAM + FLD ensemble, chi-square, RS over a cover corpus
├── cursors/         # Pixel order, RNGCursor, CursorAdapter, CipherMiddleware
├── docs/            # Technical spec, ADRs, release notes
├── mocks/           # Auto-generated gomock mocks
├── sshkey/          # ssh-ed25519 keys for sender authentication (parsing, GitHub, X25519 conversion)
├── steg/            # Encode/decode orchestration, container framing
│   ├── analysis/    # Chi-square, RS, SPAM features + FLD ensemble (spam.go, ensemble.go, linalg.go)
│   └── container/
└── testutil/        # Shared test helpers
```

### Continuous integration

Two GitHub Actions workflows:

**`test.yml`** runs on every pull request and on pushes to non-`master` branches:

1. `make vet`
2. `go test ./...`
3. `go test -race ./...`
4. `go build ./...`

**`release.yml`** runs on every push to `master`:

1. Runs `go test ./...`
2. Cross-compiles binaries for Linux, macOS, and Windows (amd64 + arm64)
3. Publishes a GitHub Release tagged `v<YYYYMMDD>-<short-sha>` with all binaries attached

---

## Known limitations

| Issue | Severity | Notes |
|---|---|---|
| MAC-then-Encrypt ordering | Low | HMAC is computed over plaintext before encryption. Unconventional (Encrypt-then-MAC is preferred), but not exploitable in this threat model since the tag is inside the encrypted channel. |
| No streaming decode | Medium | `ReadPayload` allocates the full payload in memory before returning. Very large payloads may cause high memory usage. The declared length is clamped to the carrier's capacity first, so a wrong password cannot trigger an oversized allocation. |
| Lossy formats unsupported | High | JPEG and other lossy formats destroy LSB data. Only lossless formats (PNG, BMP, TIFF) are supported. |
| Transparent carriers rejected | Low | `encode` and `test-visual` refuse a carrier with any non-opaque pixel, for every output format: PNG and BMP store straight alpha, so saving would destroy bits hidden in translucent pixels. Flatten the image onto an opaque background first. |
| Library carriers: `*image.RGBA` / `*image.NRGBA` only | Low | `steg.Encode`, `EncodeDeniable`, `EncodeLayers`, `Decode` and their parallel variants reject every other `draw.Image` type (error wraps `cursors.ErrUnsupportedImage`) before touching a pixel, because color conversion (premultiplication, luma, 16-bit truncation) would destroy the hidden bits. Convert first with `draw.Draw` into an `*image.RGBA`. An `*image.NRGBA` with translucent pixels round-trips in memory; the CLI's transparency rule is about saving to files. The CLI converts every input itself. |
| Size limits | Low | At most 2³²−1 pixels per carrier (the pixel order uses 4-byte indices), and at most 4 GiB of capacity (the container length field is 32 bits). Invalid settings (bits per channel outside 1–8, channels outside 1–3) are rejected by the library as well as the CLI. |
| Images from earlier builds | Low | The pixel order changed and there is no format version field; an older image fails to decode exactly as with a wrong password. Decode it with the binary that created it. Images in the full layout written by the build just before the grouped layout still decode. |
| Grouped images need this build | Low | `--deniable` and `--decoy-input` write the grouped layout, which older builds cannot read: they only know the full layout and report a wrong password. Default images decode with both. |
| Deniability is opt-in and its layout shows | Medium | The default layout is not deniable. `--deniable` halves the capacity, and whoever decodes a decoy learns the image is in the grouped layout, which was chosen on purpose; the image does not show whether a second payload exists, but the choice itself can be questioned. Using `--deniable` for all your images removes that tell. |
| Chaff doubles the embedding rate | Medium | Before chaff, an adversary holding the decoy password used the untouched rest of the decoy's group as an in-image reference (P_E 0.41 at 60 bytes, 0.11 at 1 KiB). Chaff and symmetric layer sizes close that (P_E ≈ 0.50 at every size, 3,000 BOSSbase images), but every grouped image changes twice the pixels of a default one: cover-vs-stego P_E at a requested 0.05 bpp (the 2,048-byte block, 0.064 bpp written in the default layout) is 0.15 against 0.21 on the same 3,000 images. The default layout does not pay this, and offers no deniability. Only three feature sets were measured. |
| Statistical steganalysis | Medium | At 1 bit per channel the encoder uses LSB matching, which chi-square and RS analysis (the tests in `steg detect`) do not see: a 1024×1536 photo reads `NO_ALERT` even when filled to capacity. A trained detector does see it. On BOSSbase (never-compressed grayscale) the SPAM + FLD ensemble reaches P_E ≈ 0.22 at 0.05 bits per pixel and ≈ 0.16 at 0.1, the same as for replacement; a short message, at the 64-byte padding floor, is 0.0035 bits per pixel in a 512×512 single-channel carrier, where the real encoder measures P_E ≈ 0.46, but medium and large payloads are still caught: P_E ≈ 0.27 for the 1,024-byte block (payloads up to 1,004 bytes) and ≈ 0.20 for the 2,048-byte block, the one a 1 KiB payload gets, on 10,000 BOSSbase images, and ≈ 0.15 for the 4,096-byte block (payloads up to 4,076 bytes) on 2,000 (see [`stegbench`](#trained-detector-stegbench)). Stronger detectors than SPAM exist, so these are upper bounds on how hard the output is to detect. Adaptive embedding ([Next steps](#next-steps)) is the answer. With 2–8 bits per channel the encoder uses replacement, and a large payload is flagged by the built-in tests. |
| Payload size only bucketed | Low | The padded block is a power-of-two bucket of at least 64 bytes, so the payload size is hidden only to within a factor of two, also for small payloads (64, 128, 256, … rather than one 4 KiB block as in earlier builds). The bucket is encrypted, but the number of changed pixels grows with it, so an embedding-rate estimate reveals it roughly. A payload that fills the carrier hides its size completely. |
| Sender tag: key-compromise impersonation | Medium | Whoever steals a recipient's SSH private key can forge sender tags that recipient accepts, as if from anyone. Inherent to static Diffie-Hellman authentication; protect the key as you would for SSH. |
| Sender tag: no forward secrecy | Low | A later leak of either private key lets the holder forge tags between that pair, including for old images. Only authenticity is affected; confidentiality rests on the password. |
| Sender tag: one recipient, main payload only | Info | A tag is for one recipient key. Several recipients, TOFU pinning of GitHub keys and tags on a decoy layer are not implemented. |
| Output not reproducible | Info | The salt is fresh on every encode, and the ±1 directions of LSB matching come from `crypto/rand`, so encoding the same input twice gives different images. Both are independent of the password. |

---

## Steganalysis

`steg/analysis` has three detectors. Two are fixed statistical tests that need no training, chi-square and RS analysis; they are what the `detect` command runs, and they are built for LSB replacement. The third is a trained classifier, SPAM features with a Fisher-linear-discriminant ensemble, which also detects LSB matching; it needs a set of cover and stego images to train on, so `steg detect` does not run it. `cmd/stegbench` trains and evaluates it (see [Trained detector: `stegbench`](#trained-detector-stegbench)).

### Chi-square test

Compares the histogram of pixel value pairs `(2k, 2k+1)` per channel. In a natural image these pairs are unequal; LSB replacement equalises them (LSB matching does not; see below). Only pairs that occur in the image count: the degrees of freedom are the number of occupied pairs minus one (shown as `df`), and the p-value is the exact chi-square upper tail. A high p-value (> 0.05) for a channel is flagged as suspicious. A channel with fewer than two occupied pairs is reported as `too few distinct values to test`, labelled `N/A`, and does not count toward the verdict.

**Performance against LSB replacement:** correctly identifies which channels were written to; untouched channels stay at p ≈ 0.0000. On a channel fully overwritten by replacement the p-value is roughly uniform between 0 and 1, so each written channel falls below 0.05 about 5% of the time by chance. A full-capacity R+G+B replacement encode therefore reads `LIKELY_STEGO` most of the time (about 86% in our estimate) and `SUSPICIOUS` otherwise; RS analysis does not have this variance.

**Against this tool's output:** at 1 bit per channel the encoder uses LSB matching, whose changes cross pair boundaries instead of equalising each pair, so the pairs stay as uneven as in the original and p stays at 0.0000 even with the carrier full. At 2–8 bits per channel the encoder uses replacement and the test works as above.

### RS analysis

Measures local pixel smoothness using regular (`R`) and singular (`S`) group fractions under a positive (`Rm`, `Sm`) and a negative (`R-m`, `S-m`) flipping mask. In a clean photograph `Rm ≈ R-m`. LSB replacement pulls `Rm` down toward `Sm` while pushing `R-m` up, so the reported asymmetry `Rm − R-m` turns negative (Fridrich, Goljan, Du). A channel with asymmetry below `−0.02` is flagged as suspicious. An image narrower than 4 pixels has no group to test: its channels are labelled `N/A` and do not count toward the verdict.

**Performance against LSB replacement:** on a 1024×1536 photograph the clean channels measure −0.002 to −0.006, and the same photo after a full-capacity replacement encode (the previous encoder) measures −0.040 to −0.048. All three stego channels are flagged and none of the clean ones are.

**Against this tool's output:** RS models the flipping pattern of replacement, and LSB matching does not produce it. At 1 bit per channel the asymmetry stays near the clean value for small and medium payloads (−0.0047 / −0.0014 / −0.0057 for a 31-byte payload on the photo above) and moves toward zero, not below −0.02, when the carrier is full (−0.0014 / +0.0014 / −0.0015). That shift is real but far from the threshold; a detector calibrated on the clean image might notice it, `steg detect` does not. At 2–8 bits per channel the encoder uses replacement and large payloads are flagged.

Both tests remain useful as detectors of LSB replacement, which is what most simple steganography tools do. A `NO_ALERT` verdict on this tool's 1-bit output says only that these two tests found nothing, which `steg detect` prints under the verdict; the trained detector below does see LSB matching.

The RS statistic is noisier on small images (below roughly 512×512), where a clean channel can cross the threshold by chance. Images whose LSB plane is already artificial (for example, synthetic images with all-even values) can have a large clean asymmetry and are not a meaningful baseline.

### Verdict thresholds

| Suspicious count | Verdict |
|---|---|
| no test could run (n = 0) | `INCONCLUSIVE` |
| 0 | `NO_ALERT` |
| 1 – (n−1) | `SUSPICIOUS` |
| all n | `LIKELY_STEGO` |

With fewer than 6 applicable tests the verdict rests on less evidence: a narrow or flat clean image can read `LIKELY_STEGO`.

`n` = number of test×channel combinations that could run, printed next to the verdict (`6 of 6 tests applicable` for an ordinary 3-channel image). Results labelled `N/A` are not in `n`. `NO_ALERT` describes the two tests, not the image.

### Trained detector: `stegbench`

`cmd/stegbench` measures how detectable an embedding method is at a given embedding rate (bits per pixel, bpp) against a detector that has been trained for it, the setting modern steganalysis assumes.

**Detector.** Second-order SPAM features (Pevný, Bas, Fridrich, IEEE TIFS 2010): truncated differences between neighbouring pixels (T = 3) in 8 directions, modelled as a second-order Markov chain, 686 features per image plane. They feed a Fisher-linear-discriminant ensemble (Kodovský, Fridrich, Holub, IEEE TIFS 2012): 51 base learners, each trained on a random 300-feature subspace and a bootstrap sample, majority vote. The paper's out-of-bag search for the number of learners and the subspace size is not implemented; both are fixed (`-learners`, `-subspace` override them). Everything is plain Go, no new dependency. The sign convention of the differences follows the paper's equation; the reference MATLAB code may pair them the other way round, which amounts to analysing the intensity-inverted image: same detection power, but not numerically identical to published features.

**Method.** For each cover image, `stegbench` makes one stego image per (method, rate):

- `replacement` — simulated LSB replacement at `round(rate × N)` uniformly random pixels with random message bits;
- `matching` — the same with LSB matching (±1 at random when the bit must change), which is what `steg encode` does at 1 bit per channel;
- `tool` — the real `steg.Encode` (1 channel × 1 bit; the plane goes into R = G = B of an RGBA image), with the payload sized to the bounded-padding bucket whose rate is closest to the requested one.

It extracts SPAM features from every cover and stego, then over several random splits trains the ensemble on half the images and tests it on the other half. A cover and its stegos always land in the same half. It reports P_E = (P_FA + P_MD) / 2 on the test half, mean ± standard deviation over the splits (P_FA: covers called stego, P_MD: stegos called cover; 0.5 is guessing), plus the fraction of covers and of stegos that chi-square and RS flag. All randomness is derived from `-seed`, so runs are reproducible, except `tool` rows (the encoder's salt and ±1 directions come from `crypto/rand`). `tool` runs Argon2id for every image, about 64 MiB per worker.

**Running it.** Covers are `.pgm` (binary P5, 8-bit) or `.png` files directly in `-dir` (grayscale, or one colour channel chosen with `-channel`). The standard corpus is BOSSbase 1.01, 10,000 never-compressed 512×512 grayscale images:

```bash
mkdir -p ~/datasets/bossbase/extracted
(cd ~/datasets/bossbase &&
  curl -O https://dde.binghamton.edu/download/ImageDB/BOSSbase_1.01.zip &&
  unzip -q BOSSbase_1.01.zip -d extracted)

# from the repository root
go run ./cmd/stegbench -dir ~/datasets/bossbase/extracted/BOSSbase_1.01
go run ./cmd/stegbench -dir ~/datasets/bossbase/extracted/BOSSbase_1.01 -methods matching -rates 0.005,0.01,0.02
go run ./cmd/stegbench -dir ~/datasets/bossbase/extracted/BOSSbase_1.01 -n 2000 -methods matching,tool -rates 0.00354,0.0094,0.1266
go run ./cmd/stegbench -h   # all flags
```

The default run (replacement and matching at 0.05, 0.1, 0.2, 0.4 and 1 bpp, 5 splits of 5,000 / 5,000 images) takes 81 s and peaks at 1.8 GB of memory on a 32-thread Ryzen 9 9950X3D.

**Results** on BOSSbase 1.01, all 10,000 images, 5 splits. "Changed" is the fraction of pixels whose value changed; chi-square and RS give the fraction of covers / stegos flagged.

| Method | Rate (bpp) | Changed | P_E (mean ± std) | P_FA | P_MD | chi-square cover / stego | RS cover / stego |
|---|---|---|---|---|---|---|---|
| replacement | 0.05 | 0.025 | 0.2259 ± 0.0033 | 0.2564 | 0.1954 | 0.000 / 0.000 | 0.019 / 0.284 |
| replacement | 0.1 | 0.05 | 0.1581 ± 0.0043 | 0.1722 | 0.1441 | 0.000 / 0.000 | 0.019 / 0.755 |
| replacement | 0.2 | 0.1 | 0.0813 ± 0.0028 | 0.0922 | 0.0704 | 0.000 / 0.001 | 0.019 / 0.945 |
| replacement | 0.4 | 0.2 | 0.0216 ± 0.0005 | 0.0210 | 0.0223 | 0.000 / 0.007 | 0.019 / 0.991 |
| replacement | 1 | 0.5 | 0.0039 ± 0.0002 | 0.0055 | 0.0022 | 0.000 / 0.945 | 0.019 / 1.000 |
| matching | 0.005 | 0.0025 | 0.4342 ± 0.0014 | 0.4551 | 0.4132 | 0.000 / 0.000 | 0.019 / 0.020 |
| matching | 0.01 | 0.005 | 0.3831 ± 0.0048 | 0.4089 | 0.3573 | 0.000 / 0.000 | 0.019 / 0.020 |
| matching | 0.02 | 0.01 | 0.3201 ± 0.0053 | 0.3500 | 0.2902 | 0.000 / 0.000 | 0.019 / 0.021 |
| matching | 0.05 | 0.025 | 0.2246 ± 0.0033 | 0.2468 | 0.2023 | 0.000 / 0.000 | 0.019 / 0.027 |
| matching | 0.1 | 0.05 | 0.1601 ± 0.0063 | 0.1806 | 0.1396 | 0.000 / 0.000 | 0.019 / 0.040 |
| matching | 0.2 | 0.1 | 0.1025 ± 0.0014 | 0.1181 | 0.0870 | 0.000 / 0.000 | 0.019 / 0.052 |
| matching | 0.4 | 0.2 | 0.0587 ± 0.0025 | 0.0701 | 0.0473 | 0.000 / 0.000 | 0.019 / 0.068 |
| matching | 1 | 0.5 | 0.0162 ± 0.0010 | 0.0207 | 0.0117 | 0.000 / 0.000 | 0.019 / 0.075 |

The real encoder matches the simulation. With the earlier 4 KiB floor, on 500 images, at the rates bounded padding could then reach in a 512×512 single-channel carrier (0.1266 bpp was the floor; then 0.2516, 0.5016 and 1.0), P_E for `tool` vs `matching` was 0.223 vs 0.208 at 0.127 bpp, 0.144 vs 0.136 at 0.25, 0.085 vs 0.079 at 0.5 and 0.031 vs 0.031 at 1.0, equal within split noise. With the 64-byte floor the reachable rates start at (52 + 64) · 8 / 262,144 = 0.0035 bpp; on 2,000 images P_E for `tool` vs `matching` was 0.4597 ± 0.0038 vs 0.4603 ± 0.0016 for the 64-byte block (0.0035 bpp), 0.3952 ± 0.0051 vs 0.3989 ± 0.0037 for 256 bytes (0.0094 bpp) and 0.1488 ± 0.0079 vs 0.1500 ± 0.0063 for 4096 bytes (0.1266 bpp).

**What this shows:**

1. **Chi-square and RS are blind to LSB matching.** Chi-square flags no matching stego at any rate; RS flags 2–7.5% of them, against 1.9% of covers. RS does catch replacement from 0.1 bpp (76% of stegos, 95% at 0.2).
2. **Against the trained detector, matching is no better than replacement at low rates.** At 0.05 and 0.1 bpp P_E is about 0.22 and 0.16 for both. Matching helps only from 0.2 bpp up (0.10 vs 0.08 at 0.2, 0.016 vs 0.004 at 1). Its benefit is against the simple tests, not against a modern detector.
3. **The embedding rate dominates.** P_E for matching goes 0.43 at 0.005 bpp, 0.38 at 0.01, 0.32 at 0.02, 0.22 at 0.05.
4. **The bounded-padding floor mattered.** The original 4 KiB minimum block was 0.127 bpp in a 512×512 single-channel carrier, where P_E was about 0.15: caught most of the time, however short the message. The floor is now 64 bytes, 0.0035 bpp for a short message in the same carrier, where P_E is about 0.45–0.46 (see [Next steps](#done-lower-the-padding-floor)). Medium and large payloads are still detected. The figures go by block, not by payload: P_E 0.27 for the 1,024-byte block (payloads of 493 to 1,004 bytes) and 0.20 for the 2,048-byte block (1,005 to 2,028 bytes, which includes a 1 KiB file), both on 10,000 BOSSbase images; 0.15 for the 4,096-byte block (2,029 to 4,076 bytes) on 2,000 images. A 4 KiB file is written as an 8,192-byte block (0.25 bpp), where the real encoder measured about 0.10 on 3,000 BOSSbase images (the 0.2 row of the single-payload table in [ADR-002](docs/adr-002-deniable-layers.md#chaff-and-symmetric-layer-sizes)). In a 1024×1536 colour image with 3 channels a short message is now about 0.0002 bits per channel value (it was about 0.007 with the 4 KiB floor). That comparison is only indicative: a detector that uses the correlation between colour channels, a different cover source and any JPEG history in the carrier all change the picture.

**Caveats.** BOSSbase is never-compressed, the easiest setting for the detector. The detector is trained on the same cover source and the same rate it is tested on, an idealised attacker. SPAM dates from 2010; stronger detectors (rich models such as SRM, convolutional networks) exist. The P_E values above are therefore an upper bound on how hard the output is to detect, not a guarantee.


### Deniability: decoy only vs decoy + hidden

> **Measured before chaff.** The numbers in this section and the next predate chaff and symmetric layer sizes (and use a 40-byte decoy, which the encoder now rejects for larger hidden payloads). With chaff, all three attackers are at P_E ≈ 0.50 for every hidden size, and a single default payload is detected like a lone payload of twice its rate: see [ADR-002](docs/adr-002-deniable-layers.md#chaff-and-symmetric-layer-sizes).

The cover-vs-stego numbers above answer "is there a payload?". Deniability needs a different question: given an image that is known to hold a decoy, is there a second layer? `stegbench -layers` measures exactly that. Both classes go through the real grouped encoder, on 1 channel × 1 bit with the plane in R = G = B, as for `tool`. The negative class is `steg.EncodeDeniable` with a 40-byte decoy (one layer, random group). The positive class is `steg.EncodeLayers` with the same decoy size plus a hidden payload. Everything else (SPAM + FLD ensemble, half/half splits by image) is as above.

```bash
go run ./cmd/stegbench -dir ~/datasets/bossbase/extracted/BOSSbase_1.01 -layers
go run ./cmd/stegbench -dir ~/datasets/bossbase/extracted/BOSSbase_1.01 -layers -decoy match -hidden 44,236,1004,4076,max
```

The two commands are the same run with the defaults spelled out. `-decoy match` gives each row a decoy of the hidden payload's size; the 40-byte decoy of the results below is rejected now for every hidden payload above 44 bytes, because the decoy's block must be at least the hidden payload's.

The results below used `-hidden 60,252,1020,4092,max`: the largest payloads of the 64-, 256-, 1024- and 4096-byte blocks then. Every block now keeps room for a sender tag, so the same blocks hold 44, 236, 1004 and 4076 bytes, the current default.

**Results** on BOSSbase 1.01, all 10,000 images, 5 splits (20 min 49 s, 5.4 GB peak on the 32-thread machine; Argon2id dominates, at eleven calls per image). "Hidden rate" is the hidden layer's own stream (length, block, tag) in bits per pixel. "Changed" counts the pixels changed by decoy and hidden together. The `matching` column is the simulated lone payload at the same rate, from a separate cover-vs-stego run on the same images (44 s):

| Hidden payload | Hidden rate (bpp) | Changed | P_E decoy vs decoy + hidden | P_E lone payload (`matching`) | RS decoy / layers |
|---|---|---|---|---|---|
| 60 B (64-byte block) | 0.0031 | 0.0033 | 0.4629 ± 0.0029 | 0.4572 ± 0.0020 | 0.019 / 0.020 |
| 252 B | 0.0089 | 0.0062 | 0.4031 ± 0.0021 | 0.3928 ± 0.0044 | 0.019 / 0.021 |
| 1020 B | 0.0323 | 0.0179 | 0.2737 ± 0.0048 | 0.2680 ± 0.0051 | 0.019 / 0.024 |
| 4092 B | 0.1261 | 0.0648 | 0.1397 ± 0.0037 | 0.1400 ± 0.0032 | 0.019 / 0.044 |
| whole group (16,336 B) | 0.4998 | 0.2516 | 0.0450 ± 0.0023 | 0.0447 ± 0.0020 | 0.019 / 0.071 |

Chi-square flags none of either class. A 2,000-image run (4 min 14 s) gave the same picture (0.468, 0.410, 0.281, 0.151, 0.053).

**What this shows:**

1. **Against a whole-image detector, proving a hidden layer is as hard as detecting a lone payload of the same size, and no harder.** At every size the decoy-vs-layers P_E is within about 0.01 of the lone-payload P_E at the same rate. It is slightly higher for small payloads, where the decoy's own changes add noise to both classes. The decoy neither hides the second layer nor gives it away. That is the bound the design promised ([ADR-002](docs/adr-002-deniable-layers.md)), now measured.
2. **So deniability is a size budget** (and a smaller one against an attacker who uses the layout, below). A hidden payload that fits the 64-byte block (60 bytes) is near guessing (P_E 0.46); 256 bytes is 0.40; at 1 KiB the detector is right about 73% of the time, and at 4 KiB 86%. Filling the group is caught 95% of the time. Keep the hidden payload small, and the carrier large: the rate, not the byte count, is what matters.
3. **RS starts to notice large hidden layers** (4.4% and 7.1% flagged vs 1.9% for decoy-only), as it does for lone matching payloads. Chi-square stays blind.

#### Group-aware attackers

The detector above ignores the layout. But the partition into groups is public (keyed only by the salt), and under coercion the adversary also holds the decoy password. `stegbench -layers -features` adds two attackers that use this:

- **`group` (no password).** It computes the partition from the plaintext salt and compares the two groups of the same image. The features are *masked residuals* (`analysis.MaskedResiduals`): six high-pass residuals (first-order → and ↓, second-order horizontal, vertical, diagonal and anti-diagonal, truncated to ±4) plus the joint histogram of the horizontal and vertical second-order residuals, all computed on the whole plane but counted only at centre pixels of one group. A ±1 change moves the residuals centred on it and those of its neighbours, but the neighbours fall in either group at random, so what differs between the two groups' histograms is each centre's own change. The attacker does not know which group holds the decoy, so it orders them by noisiness (the share of zero second-order residuals) and uses f(noisier) − f(quieter) and f(quieter): 270 values.
- **`decoy` (decoy password known).** With the decoy keys it knows the decoy's group and exactly which pixels the decoy wrote (`steg.LayerFootprint`). It compares the other group with the decoy's group minus the decoy's pixels, which is untouched cover in both classes: an in-image reference. Features f(other) − f(reference) and f(reference), 270 values.

Both use the same FLD ensemble (the default subspace min(300, dim) is the whole 270-D vector, so the ensemble is bagged FLDs), and every row of a hidden size is trained and tested on the same embedded images, so the columns are directly comparable.

```bash
go run ./cmd/stegbench -dir ~/datasets/bossbase/extracted/BOSSbase_1.01 -layers -features spam,group,decoy
```

**Results**, all 10,000 BOSSbase images, 5 splits, 40-byte decoy (33 min 27 s with 16 workers; extraction dominates, now including one more Argon2id call per image and feature set for `decoy`). The `spam` column is the table above again, re-measured (the encoder's randomness moves it by at most 0.002):

| Hidden payload | Hidden rate (bpp) | P_E `spam` (no layout) | P_E `group` (no password) | P_E `decoy` (decoy password) |
|---|---|---|---|---|
| 60 B (64-byte block) | 0.0031 | 0.4626 ± 0.0018 | 0.4765 ± 0.0049 | 0.4060 ± 0.0048 |
| 252 B | 0.0089 | 0.4014 ± 0.0011 | 0.4289 ± 0.0029 | 0.2735 ± 0.0037 |
| 1020 B | 0.0323 | 0.2749 ± 0.0060 | 0.1523 ± 0.0025 | 0.1138 ± 0.0018 |
| 4092 B | 0.1261 | 0.1399 ± 0.0033 | 0.0399 ± 0.0011 | 0.0335 ± 0.0010 |
| whole group (16,336 B) | 0.4998 | 0.0462 ± 0.0013 | 0.0109 ± 0.0013 | 0.0084 ± 0.0006 |

A 2,000-image run (6 min 47 s) gave the same ordering (`decoy` 0.421, 0.283, 0.129, 0.039, 0.013).

**What this shows:**

1. **The decoy password is worth a lot to the adversary.** With it, the hidden layer is easier to prove at every size than with any attacker that lacks it, and easier than a lone payload of the same size. At 252 bytes the detector goes from right 60% of the time (`spam`) to 73%; at 1 KiB from 72% to 89%; at 4 KiB from 86% to 97%. The reason is the in-image reference: the untouched part of the decoy's group is the same cover, with the same content and noise, so the attacker no longer has to tell "noisy image" from "modified image" across different pictures.
2. **The partition helps even without the password, but only for larger layers.** From 1 KiB up the `group` attacker is far better than `spam` (0.15 vs 0.27 at 1 KiB, 0.04 vs 0.14 at 4 KiB). Below that it is worse than `spam`: when the hidden layer is small, the noisiness ordering often picks the wrong group, and the comparison loses its reference.
3. **The size budget under coercion is smaller than the `spam` table suggested.** Only a payload in the 64-byte block stays close to guessing against the decoy-password attacker (P_E 0.41, right 59% of the time), and that is already measurably worse than for a lone 60-byte payload (0.46). The hidden layer is for keys, passwords and short notes; anything of a kilobyte or more in a 512×512 single-channel carrier should be considered provable by an adversary who has the decoy password.

These attackers are simple: hand-picked residuals of order one and two, 270 features, no rich model (SRM) or network. Stronger features would do better, so the `decoy` column is still an upper bound on how hard a hidden layer is to prove, on top of the BOSSbase caveats above.

---

## Next steps

The weakest point of the design is not the cryptography but the detectability
of the embedding itself. Until recently `steg detect` flagged every image the
tool produced, without needing the password. LSB matching and bounded padding
(below, done) put the tool's 1-bit output out of reach of chi-square and RS
analysis. `stegbench` (also done) shows that a trained detector still sees it,
and that the embedding rate is what decides how well. Lowering the padding
floor (done) cut that rate for short messages; the remaining items make each
changed bit harder to see or improve the tooling.

### Done: LSB matching instead of LSB replacement

Every colour value is a number between 0 and 255, and its lowest bit is whether
it is even or odd. Replacement forced that bit directly, so a pixel never left
its pair (100↔101, 102↔103, …): encrypted data, half zeros and half ones,
evened out the counts inside every pair, which is exactly what chi-square
measures. At 1 bit per channel the encoder now adds or subtracts 1 at random
when the bit must change (0 can only go up, 255 only down), so a value at 100
that must carry a 1 becomes 101 or 99. The decoder reads the same bit and was
not changed. The ±1 directions come from a per-cursor ChaCha8 generator seeded
from `crypto/rand`, independent of the password and keys. With 2–8 bits per
channel the encoder still uses replacement.

**Measured effect:** on `dude.png` filled to capacity, chi-square p went from
0.62 / 0.13 / 0.95 to 0.0000 on every channel, and RS asymmetry from about
−0.043 to between −0.0015 and +0.0014: `LIKELY_STEGO` became `NO_ALERT` (labelled
`CLEAN` at the time).

### Done: Bounded padding

The padded block became `max(4096, nextPowerOfTwo(4 + payload))` bytes (the
floor is now 64, see below), or the whole carrier when that bucket does not
fit, and pixels past the end of the stream keep their original values. Because the pixel order after the salt
is keyed by Argon2id output, the touched pixels are a keyed pseudorandom
subset spread over the image.

**Measured effect:** a 31-byte text in `dude.png` changed 9,724 pixels (0.62%)
instead of 1,375,953 (87.5%), with the 4 KiB floor it had then. The cost is
that the payload size is hidden only to within a power of two (see
[Security design](#security-design)).

### Done: Steganalysis benchmark

`cmd/stegbench` trains a SPAM + FLD-ensemble detector and measures P_E for
simulated replacement, simulated matching and the real encoder across
embedding rates (see [Trained detector: `stegbench`](#trained-detector-stegbench)).

**Measured effect:** on BOSSbase, matching is no harder to detect than
replacement at 0.05 and 0.1 bpp (P_E ≈ 0.22 and 0.16 for both), and the 4 KiB
padding floor in a 512×512 single-channel carrier was 0.127 bpp, where the
real encoder was caught most of the time. That led to the next item.

### Done: Lower the padding floor

Small payloads are the common case, and for them the 4 KiB minimum block, not
the payload, set the embedding rate: a 31-byte message was written as a
4,148-byte stream. The floor is now `steg.MinPaddedBlock` = 64 bytes, so the
same message is a 116-byte stream. The stream is 52 bytes of framing (salt,
length, tag) plus the block, so below 64 the framing dominates and a smaller
floor buys almost nothing. Only the encoder's `paddedSize` changed; the
decoder already accepted any container length, and builds from before and
after the change decode each other's images.

**Measured effect:** `stegbench`, LSB-matching simulation on all 10,000
BOSSbase images (512×512, one channel, 5 splits), at the rate each candidate
floor gives for a minimal message:

| Floor (bytes) | Rate (bpp) | P_E |
|---|---|---|
| 16 | 0.0021 | 0.4716 ± 0.0014 |
| 32 | 0.0026 | 0.4643 ± 0.0012 |
| 64 | 0.0035 | 0.4507 ± 0.0015 |
| 128 | 0.0055 | 0.4278 ± 0.0031 |
| 256 | 0.0094 | 0.3894 ± 0.0045 |
| 512 | 0.0172 | 0.3333 ± 0.0035 |
| 1024 | 0.0328 | 0.2680 ± 0.0040 |
| 2048 | 0.0641 | 0.1997 ± 0.0052 |
| 4096 | 0.1266 | ≈ 0.15 (0.1500 ± 0.0063 on 2,000 images) |

The real encoder agrees (2,000 images, `tool` vs simulation: 0.4597 vs
0.4603 at the 64-byte block, 0.3952 vs 0.3989 at 256, 0.1488 vs 0.1500 at
4096). For a short message in a 512×512 single-channel carrier the trained
detector went from being right about 85% of the time to about 54%. In
`dude.png`, measured side by side, a 31-byte text now changes 260 pixels
(0.0165%) instead of 9,682 (0.62%), and a 1,000-byte payload, now in the
1024 bucket, 2,502 (0.16%); `steg detect` still reads `NO_ALERT`.

The cost is size-hiding: below 4 KiB payload sizes now fall into buckets of
64, 128, 256, … bytes instead of all sharing one 4 KiB block. The bucket is
encrypted, and what an observer could estimate is the amount of change in the
image, which at these rates is hard to measure, but it is a real reduction.
Medium and large payloads are still detected. In the table above (10,000
BOSSbase images, the last row 2,000), the 1,024-byte block (payloads up to
1,004 bytes) is at P_E 0.27, the 2,048-byte block, which is the one a 1 KiB
payload gets, at 0.20, and the 4,096-byte block (payloads up to 4,076 bytes)
at 0.15. BOSSbase is the easy case for the
detector, and SPAM is from 2010.

### Done: Deniable layers (grouped layout)

The carrier is split into two disjoint pixel groups; a payload owns one, a
decoy can take the other, and a single payload sits in a random group so the
two cases look alike. Design, threat model and the measurements that ruled
out the format-free alternative are in
[ADR-002](docs/adr-002-deniable-layers.md).

**Measured effect:** before chaff, a detector holding the decoy password
compared the other group with the untouched rest of the decoy's group and
reached P_E 0.41 at 60 bytes and 0.11 at 1 KiB. With chaff and symmetric
layer sizes, that attacker, one that only knows the public partition and a
whole-image SPAM detector are all at P_E ≈ 0.50 from 60 bytes to a whole
group (3,000 BOSSbase images). The cost: a single payload is detected against
its cover like one of twice the rate
([ADR-002](docs/adr-002-deniable-layers.md#chaff-and-symmetric-layer-sizes)).

### 1. Adaptive embedding

LSB matching defeats chi-square and RS, but not a trained detector: at the
same rate it is as detectable as replacement up to 0.1 bpp. Adaptive
embedding attacks the other factor, how visible each change is. Syndrome-trellis
codes (STC) carry the same message with fewer changes per bit, and a cost
function places those changes in noisy, textured regions instead of smooth
ones such as sky or walls.

The decoder does not need the costs. With syndrome coding the message is the
syndrome of the carrier's LSBs along the keyed order, under a parity-check
matrix that both sides build from public parameters and the stream length.
Only the encoder's search uses the costs, so they can be computed from the
whole cover, changes stay ±1, and samples that should not change can be given
a prohibitive cost without telling the decoder. (No bit plane is left
unmodified anyway: a ±1 change alters the upper seven bits about half the
time.)

What changes is the on-image format. The code parameters become part of it.
The decoder has to learn the stream length before it can build the matrix (a
fixed-rate header, or one try per padding bucket with the HMAC deciding). The
gain shrinks as the carrier fills and is zero at one bit per sample. A ternary
(±1) code makes the decoder read two bit planes. It is the way to improve P_E
at medium rates, where the lower floor does not help, and it is a much larger
change than the floor was.

### 2. Close the loop with `detect`

The benchmark part of this item is done (`stegbench`). What remains is having
`encode` run the steganalysis on its own output and warn when the result is
detectable. Chi-square and RS no longer flag 1-bit output, so with them the
warning is mainly useful at 2–8 bits per channel; the SPAM ensemble needs a
trained model, which the CLI does not ship. `TestEncoderOutputEvadesDetectors`
and `TestEncoderOutputReplacementAboveOneBit` in `steg/analysis` guard the
chi-square and RS behaviour.

### 3. Pipe mode

Read the payload from stdin and write to stdout so `steg` composes with
`tar`, `gpg`, or `age` in a pipeline.

---

## Roadmap

- **Lossless WebP support** — extend format support beyond PNG, BMP, and TIFF.
- **Streaming decode** — avoid loading the full payload into memory for large files.
- **16-bit image depth** — exploit the extra bits-per-channel available in 16-bit PNG/TIFF carriers.

---

<sub>P.S. The author's avatar is a valid steg image. Nothing to see there, really.</sub>
