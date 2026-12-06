# ADR-004: A JPEG mode that survives WhatsApp's recompression

Status: experimental, implemented (packages `jpegdct` and `stegjpeg`, CLI
`steg encode --channel whatsapp`, `steg decode` and `steg capacity` on a JPEG
input). The format may still change.

## Goal

Hide a payload in a photo sent through WhatsApp on iPhone, which re-encodes
every image: it resizes to at most 1280 px, re-encodes at IJG quality 75 with
4:2:0 chroma and sends a progressive JPEG. The PNG mode cannot survive this:
the channel rewrites every pixel. The scheme is a port of the Python
prototype in the steg-channel-test folder (`proto/wa.py`). The prototype
decoded intact on 8 of 8 real iPhone sends. The Go port is not
bit-compatible with it.

## Scheme

1. **Carrier** (`stegjpeg.Prepare`). The sender prepares the photo before
   embedding:
   - apply the EXIF orientation;
   - scale the longest side down to 1280 px (Catmull-Rom);
   - map pixel values 0..255 to 8..247;
   - encode at quality 75, 4:2:0, with `image/jpeg` (IJG tables);
   - run one simulated channel pass.

   The result is close to a fixed point of the channel, so the channel's own
   changes are rare. The simulated pass is not plain `image/jpeg`: it decodes
   with libjpeg's "fancy" chroma upsampling and libjpeg's YCbCr->RGB
   rounding. Plain `image/jpeg` changes about 0.1-0.3% of the usable
   coefficients on every pass; with the libjpeg behaviour a pass changes
   0.002-0.025%, the same order as libjpeg/PIL and the iPhone.
2. **Slots.** The payload goes only in luma AC coefficients with
   0 < u+v <= 4, 14 per block, taken in order of u+v and then u. A slot is
   usable when |c| >= 2. A bit is the parity of |c|. A change moves |c| by 1
   in a random direction (from `crypto/rand`), never below 2 (2 always
   becomes 3), so a usable coefficient stays usable.
3. **Wet MCUs.** An MCU is 2x2 luma blocks. It is "wet" when its pixels,
   rebuilt from its own coefficients only, come within 2 levels of 0 or 255
   in R, G or B. The rebuild dequantizes, runs an integer fixed-point IDCT,
   takes the nearest chroma sample and applies the JFIF matrix without
   clamping. It is integer arithmetic so every platform gets the same answer.
   Sender and receiver both skip wet MCUs, because the iPhone rewrites blocks
   with clipped pixels.
   - The sender recomputes the mask on its own output. When its changes make
     an MCU clip, it redraws the change directions in that MCU: all towards
     smaller |c| on attempt 1, random after that.
   - After 6 attempts, an MCU that still clips is left clipping on purpose
     ("junk"), so the receiver also sees it as wet.
   - The sender locks its configuration after attempt 0. It re-chooses only
     if the junk MCUs would erase more than 12% of the stream.
   - At most 40 attempts.
4. **Segments.** The luma blocks are shuffled by a keyed permutation
   (ChaCha8 Fisher-Yates, `cursors.ShuffleGroup`) and cut into segments of
   SEG blocks, SEG in {16, 32, 64}. A segment carries at most L bits, L in
   {96, 88, ..., 8}, in its usable slots in order. The receiver recounts the
   usable slots itself. A slot entering or leaving the usable set (|c|
   crossing between 1 and 2) therefore only desynchronises the rest of its
   own segment. Stream bits past a segment's count are erasures.
   - The sender picks the smallest L whose stream holds the codeword bytes
     it writes (ties go to the larger capacity), among the configurations
     where segment shortfall erases at most 6% of the stream bytes.
   - The receiver tries all 36 configurations.
5. **Error correction.** The stream bytes go through a keyed permutation
   and are cut into Reed-Solomon codewords over GF(256) (polynomial 0x11d,
   generator roots alpha^0..alpha^(p-1)). A damaged segment is spread over
   many codeword bytes. The decoder handles errors and erasures
   (Berlekamp-Massey started from the erasure locator, Chien search,
   Forney) and corrects any mix with 2*errors + erasures <= p.
   - **Short frames** (payload + 36 <= 120 bytes) are one shortened
     codeword of k data and p parity bytes, k from a fixed bucket table
     (see "Short codewords"). The 255 - k - p leading zeros of the
     shortened code are known to both sides and never written.
   - **Longer frames** use full RS(255, 143) codewords, 112 parity bytes
     each, as in v1.
   - A byte is erased when any of its bits is past its segment's count.
   - The first codeword starts with the length, so the receiver knows how
     many codewords follow. It does not know the shape in advance, so in
     every configuration it tries each short bucket, then full codewords;
     a decoded length is accepted only if it maps back to the shape it was
     read with.
6. **Frame and crypto.** The frame is `[len XOR mask (4)][salt (16)][AES-256-GCM(payload) + tag (16)]`,
   padded with random bytes to its short bucket or to whole full codewords.
   The overhead is 36 bytes.
   - `Argon2id(password, salt0, t=2, m=64 MiB, p=4, 68 bytes)`, the
     parameters of the PNG mode, with the fixed salt
     `salt0 = SHA-256("github.com/pableeee/steg jpeg-channel v2 argon2id")[:16]`.
   - Its output gives: a layout key (from which SHA-256 derives the block
     key and the byte-permutation key), a 32-byte AEAD master key, and the
     4-byte length mask.
   - AEAD key = HKDF-SHA256(master, per-image random salt, info). The nonce
     is zero, which is safe because the key is unique per salt. The
     additional data is the masked length.
   - The receiver accepts a payload only if GCM authenticates it.

## Short codewords (v2)

In v1 every payload wrote at least one whole RS(255, 143) codeword: 2,040
bits, about 1,000 coefficient changes, even for 1 byte. Detectability
follows the change count (see "Detectability"), and the same ~1,000
changes made some carriers fail with `ErrClipping` for any payload. v2
writes short frames as one shortened codeword whose parity is
proportional to its data.

| Bucket k (data bytes) | Payload bytes | Parity p | Codeword n = k + p | Changes, 1280 px (median) |
|---|---|---|---|---|
| 40 | 0-4 | 40 (floor) | 80 | ~315 |
| 64 | 5-28 | 51 | 115 | ~455 |
| 96 | 29-60 | 76 | 172 | ~680 |
| 120 | 61-84 | 94 | 214 | ~850 |
| 143 (full) | 85-107, then 143 per codeword | 112 | 255 | ~1,000 per codeword |

- **Parity rule:** p = max(40, ceil(k * 112/143)), the full code's ratio
  with a floor of 40 bytes. The floor only lifts the smallest bucket (the
  ratio gives 32 there).
- **Sender:** the smallest bucket that holds payload + 36, padded with
  random bytes; frames over 120 bytes use full codewords. `choosePlan`
  needs the stream to hold the n bytes actually written.
- **Receiver:** in each of the 36 configurations it tries the 4 short
  buckets, then full codewords. Decode time barely changes, since
  Argon2id dominates (see "Robustness evidence").
- **Length hiding:** the bucket also hides the exact length. A recipient
  with the password learns the real length anyway; an outsider who could
  count changes would at most learn the bucket (the change count grows
  with n), never the exact length.
- **Format version:** the layout of a frame now depends on its length, so
  the domain strings moved to `v2`. v1 images (one real send, test 17)
  no longer decode.

### Choosing the parity floor (real-channel replay)

Method: `stegjpeg/replay_test.go`'s replay of the coefficient changes the
iPhone made on the 8 real sends, on new encodes with a random layout key
per trial (so the channel's changes land on different codeword bytes).
For each trial the exact RS budget a codeword needs (erasures + 2 *
errors, counted against the codeword that was written, so it is known
even past p) is divided by p. The rule was: the worst trial must stay at
or below about 60% of p. Short codewords have more variance than full
ones, so the target is the maximum, not the mean.

The smallest bucket (k = 40), 1-byte payloads, 1,000 trials per case,
worst budget / p:

| Case | p = 32 (ratio only) | p = 40 | p = 48 |
|---|---|---|---|
| 09 | 0.375 | 0.350 | 0.354 |
| 10c | 0.500 | 0.375 | 0.333 |
| 11 | 0.562 | 0.475 | 0.458 |
| 12 | 0.062 | 0.050 | 0.042 |
| 13 | **0.625** | 0.450 | 0.458 |
| 14 | 0.125 | 0.100 | 0.125 |
| 15 | 0.281 | 0.275 | 0.250 |
| 16 | 0.188 | 0.150 | 0.167 |
| changes (median) | 283 | 315 | 347 |

The ratio alone (p = 32) went past the target in case 13 (20 of 32).
p = 40 brings the worst to 0.475; p = 48 buys almost nothing more for 32
more changes. Hence the floor of 40.

The final table, 500 trials per case and bucket, worst budget / p (no
trial failed):

| Case | k 40 (1 B) | k 64 (28 B) | k 96 (60 B) | k 120 (84 B) | full, 300 B (3 codewords) |
|---|---|---|---|---|---|
| 09 | 0.300 | 0.333 | 0.250 | 0.245 | 0.259 |
| 10c | 0.375 | 0.373 | 0.329 | 0.330 | 0.375 |
| 11 | 0.450 | 0.451 | 0.355 | 0.362 | 0.357 |
| 12 | 0.050 | 0.039 | 0.026 | 0.021 | 0.018 |
| 13 | 0.500 | 0.431 | 0.434 | 0.511 | over capacity |
| 14 | 0.100 | 0.078 | 0.053 | 0.085 | 0.071 |
| 15 | 0.300 | 0.275 | 0.303 | 0.234 | 0.250 |
| 16 | 0.150 | 0.118 | 0.105 | 0.085 | 0.089 |

Proportional parity holds up: the short buckets' tails are the same order
as the full codeword's. The worst short-codeword trial is 0.511 (case 13,
the dark night photo, k = 120). Means are 0.00-0.21 of p everywhere.
Caveats: 8 real sends, one phone; the replay reuses the phone's changes
for the original sends on new encodes, which is close to but not exactly
what the phone would do to the new image.

## Decision: no public salt stream

The PNG mode derives everything from Argon2id(password, random salt) and
stores the salt in plaintext at public positions. Doing the same here would
need the salt to survive the channel without any key. That means
redundancy at public positions: a strong RS code, repetition, or both. Any
such code is publicly checkable. Anyone with this tool could RS-decode the
public positions of any JPEG and learn, with certainty, whether it carries a
payload. That is a perfect distinguisher, far worse than any statistical
steganalysis. Hiding the salt's positions or contents behind a cheap
password-derived key would instead let a password guesser check guesses
without paying for Argon2id.

So the layout key comes from Argon2id with a fixed salt, and the per-image
random salt lives inside the protected stream, where it only makes the AEAD
key unique per image.

- **Cost:** an attacker can precompute Argon2id over a password dictionary
  once and reuse it against every image (no per-image salt in the expensive
  step). Each guess still costs one Argon2id (64 MiB), and attacking a single
  image costs the same as in the PNG mode.
- **Benefit:** no structure an outsider can check.

This replaces the proposal of a public "salt stream". If per-image Argon2id
salting matters more than this distinguisher, the salt stream can be added
in a v2 with a different domain string.

## Threat model notes

- **Confidentiality and integrity:** AES-GCM under a password-derived key.
  The wrong password, or too much damage, gives `ErrNothingFound`, never
  wrong data. RS miscorrection is possible when there are as many erasures
  as parity symbols; the GCM tag catches it.
- **No deniable layers and no sender authentication** in this mode. The CLI rejects
  `--deniable`, `--decoy-input` and `--auth-key` together with `--channel`.
- **Detectability:** measured, poor; see "Detectability" below.
- **Payload length.** Short payloads are padded to their bucket (above)
  and longer ones to whole codewords, so the exact length is inside the
  encrypted frame only. The length field is XOR-masked with a password-derived
  constant. Two images under the same password therefore have masked lengths
  whose XOR is the XOR of the real lengths. Reading the stream needs the
  password anyway.
- **The same password gives the same block permutation** across images (a
  consequence of the fixed Argon2id salt). That matters only to someone who
  already has the password.

## Detectability

The table below was measured on the Python prototype (`proto/wa.py`, v1
format: every payload writes a whole codeword), whose changes are the
same as this package's (same slots, ±1 rule, wet-MCU rule and range
mapping). Detector: DCTR features with an FLD ensemble, trained and tested
on BOSSbase 1.01 (10,000 grayscale 512×512 images, 9,714 usable), mean over
5 half/half splits by image. P_E is the detector's error rate on held-out
images (0.5 = guessing). Controls: cover vs cover 0.500, cover vs one more
channel pass 0.500; nsF5 at 0.1 bpnzac gives 0.206, in line with published
DCTR results.

| Payload | Changes (median) | P_E | P_E of nsF5 with as many changes |
|---|---|---|---|
| 1 byte | 1,014 | 0.076 | 0.071 |
| 10% of capacity | 1,021 | 0.057 | 0.052 |
| 25% | 2,035 | 0.011 | 0.011 |
| 50% | 3,977 | 0.002 | 0.003 |
| 100% | 5,044 | 0.001 | 0.004 |

- **Per change, the scheme is as detectable as nsF5.** The cost is the
  number of changes: in v1 any payload writes a whole codeword (2,040 bits, about
  1,000 changes), RS costs 1.78×, and there is no matrix embedding.
- **The channel does not hide it:** the recipient's copy scores the same.
- **The ±1 random direction and the 2→3 rule are the least detectable of
  the rules tried**, and the low-frequency band beats high frequencies.
  The 2→3 rule leaves a simple trace (the |c|=3 : |c|=2 ratio), weaker than
  DCTR. Writing into the first L slots of each segment costs about 0.015
  in P_E against uniform positions.
- **The 8..247 range mapping alone:** DCTR barely sees it (P_E 0.42), but
  the share of pixels at the extremes separates prepared photos with P_E
  0.19 (98% of plain photos have pixels near 0 or 255).
- **Caveats:** idealized detector (same cover source and payload size);
  512×512 grayscale. At 1280 px a payload is spread over about 6× more
  coefficients; extrapolating, a short message would be near P_E 0.4
  (not measured).
- **v2 (short codewords):** the change count of a short message drops
  from about 1,000 to 315-850 (table in "Short codewords"; 1 byte on the
  512×512 BOSSbase covers: median 319 changes against 1,018 for the Go v1
  encoder). P_E of the Go v1 and v2 encoders on the same covers: pending
  (being measured with a separate harness).

| Encoder | Payload | Changes (median) | P_E |
|---|---|---|---|
| Go v1 | 1 byte | 1,018 | pending |
| Go v2 | 1 byte | 319 | pending |
| Go v2 | 10% of capacity | pending | pending |
| Go v2 | 25% of capacity | pending | pending |

- **Ideas, untested:** keyed random positions within a segment; syndrome coding
  inside the RS layer; content-adaptive costs; mapping only the MCUs that
  would clip.

## Robustness evidence

- `stegjpeg/replay_test.go` adds the coefficient changes the iPhone really
  made (sent -> received, for each of the 8 real sends) to a new Go encode
  of the same carrier, and decodes. Set `STEGJPEG_CHANNEL_DIR` to run it.
  It encodes 1 byte, the largest payload of each short bucket above the
  first (28, 60, 84 bytes) and the real message, each under its own
  password. With 20 passwords per case and size, all 800 decode. The
  parity-floor study above ran the same replay with 28,000 more trials.
- Simulated passes (`stegjpeg.Channel`) in `stegjpeg_test.go`.
- A real send of a Go-made v1 image (test 17: 1,500 bytes in a 1280×960 photo)
  came back with 0.0003% of AC coefficients changed and decoded intact.
  Test 18 (a 59-byte message in one 96 + 76 codeword, 672 changes) is
  ready to send; it decodes after 2 simulated passes.
- Carriers near the clipping limit: `stegjpeg/clipping_test.go`
  (`STEGJPEG_CLIP_COVERS`), on the 12 BOSSbase covers where the prototype
  refused a 1-byte payload. With v1 (one full codeword, ~1,000 changes) 3
  of them refused 1 byte under every password tried, 3 more under some,
  and `Capacity` reported 0 for 8. With v2 (~300 changes) all 12 take
  1 byte under all 3 passwords, and their `Capacity` is 60-107 bytes. On
  the real 1280 px carriers `Capacity` is unchanged (full codewords).
- Decode time on a 1280×960 image (idle 32-thread machine): v2 43-53 ms,
  v1 45-58 ms, for right and wrong passwords and payloads from 1 to 300
  bytes; about half is Argon2id. Trying the 4 short buckets in each of the
  36 configurations adds no measurable time.
