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
   - encode at quality 75, 4:2:0, with `image/jpeg` (IJG tables);
   - run one simulated channel pass.

   The result is close to a fixed point of the channel, so the channel's own
   changes are rare. Pixel values are left as they are; v1 and v2 mapped
   them to 8..247 first, which gave the carrier away (see "Carrier pixel
   range (v3)"). The simulated pass is not plain `image/jpeg`: it decodes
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
   with clipped pixels. Since v3 this rule alone handles clipping.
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
   {96, 88, ..., 8}, in its first L usable slots. The receiver recounts the
   usable slots itself. A slot entering or leaving the usable set (|c|
   crossing between 1 and 2) therefore only desynchronises the rest of its
   own segment. Stream bits past a segment's count are erasures.
   - **Slot order (v3):** blocks in segment order; within a block, its
     usable slots in a keyed order. Every potential slot (block, slot) gets
     a priority from ChaCha8 keyed by a third layout subkey ("slots"), one
     Uint64 per (block, slot) in block-major order; it depends only on the
     key and the position, never on coefficient values. v2 took the slots
     in frequency order, so with a small L the changes piled onto the
     lowest frequencies of each segment's first blocks (see "Slot order
     (v3)").
   - The sender picks the smallest L whose stream holds the codeword bytes
     it writes (ties go to the larger capacity), among the configurations
     where segment shortfall erases at most 6% of the stream bytes. If
     none qualifies, a sender-only fallback accepts a configuration whose
     stream holds the frame and where shortfall erases at most 25% of the
     parity of each codeword actually written (erased bytes outside the
     written codewords cost nothing); see "Dark photos" below.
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
     `salt0 = SHA-256("github.com/pableeee/steg jpeg-channel v3 argon2id")[:16]`.
   - Its output gives: a layout key (from which SHA-256 derives the block
     key, the slot-priority key and the byte-permutation key), a 32-byte AEAD master key, and the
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

The "Changes" column was recorded with the encoder's counter before it was
fixed: it left out the changes kept in junk MCUs, so it was short whenever
an encode left any. New encodes with the fixed counter give medians of
about 320 / 460 / 700 / 860 for the four short buckets, 1 to 3% more.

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

## Slot order (v3)

v2 wrote a segment's bits into its usable slots in frequency order
(u+v, then u), block by block. With the small L that short payloads use
(8 bits per 16-block segment), nearly every change landed on the first
usable slots of the first block, i.e. the lowest frequencies; the prototype
study estimated this cost about 0.015 in P_E against uniform positions. v3
orders the slots of each block by a keyed priority, so the first L spread
over the whole band in proportion to the usable coefficients.

Two orders were tried; the one shipped keeps the blocks in segment order:

- **Whole segment by priority** (every usable slot of the segment sorted
  by its priority, first L). This spreads the changes over all the
  segment's blocks, but it puts nearly every block within reach of the
  first L, so an MCU whose wet flag flips in the channel desyncs the
  segment wherever it is. In v2 only a flip among the segment's first
  blocks mattered. The real sends have 0-29 wet flips each (case 11: 29,
  13: 11, 16: 9), and on the replay (20 passwords per case and size) this
  order doubled the RS budget on those photos (case 11, 1 byte: median 17
  of 40 against 6; case 13, 166 bytes: median 94 of 112 against 51, with one
  failed decode).
- **Within each block by priority** (shipped). Robustness is the same as
  v2: 160 of 160 replays decode, with the same budgets (case 11, 1 byte:
  median 7, max 14; case 13, 166 bytes: median 54, max 79).

The change is a format break: the domain strings moved to `v3`; v2 images
(test 18) no longer decode.

## Carrier pixel range (v3)

v1 and v2 mapped every pixel value to 8..247 before encoding the carrier,
because the iPhone rewrites blocks with clipped pixels (test 10 of the
prototype failed on a dark photo with a saturated screen). The mapping
empties both ends of the histogram, and a one-number test (the share of
decoded luma pixels <= 4 or >= 251, threshold learned on half the images)
separates mapped carriers from plain ones with P_E 0.18 on 2,000 BOSSbase
images, with no payload at all. That made it the strongest tell for short
messages. Wet MCUs, which both sides skip, were added after the mapping,
so the mapping was re-evaluated against four alternatives.

Variants (all with v3 slot order): `linear` (v2's 8..247 mapping), `none`,
`knee32` (identity on 32..223, a C1 quadratic into 8..32 and 223..247),
`knee16` (identity on 16..239, into 4..16 and 239..251), `local` (knee32
only around the MCUs that clip without a mapping, weight 1 on them and a
smoothstep falloff to 0 over 24 px, iterated on newly clipping MCUs).

Pixel-extreme test against `none` carriers, 2,000 BOSSbase images, P_E
(0.5 = no tell), at the study's threshold (4) and at the best of 0-8 for
each variant:

| Variant | P_E, <= 4 or >= 251 | P_E, best threshold |
|---|---|---|
| linear (v2) | 0.181 | 0.181 |
| knee32 | 0.195 | 0.195 |
| local | 0.242 | 0.219 |
| knee16 | 0.388 | 0.330 |
| none | 0.5 by definition | 0.5 |

Every mapping that moves the extremes leaves this tell; even `local`
does, because the pixels near 0 and 255 are mostly in the MCUs that clip.
Embedding does not change it (stego vs its own cover: P_E 0.500).

Robustness and capacity (v3 code; 3 passwords at 1 byte and one at 25% of
capacity per image; round trips through two `Channel` passes and through
two PIL quality-75 passes, the prototype's simulator):

| Variant | Real photos (8): capacity median / p10, wet MCUs (mean) | BOSSbase (300): capacity median / p10, share with none, wet MCUs (mean) | ErrClipping | Round trips |
|---|---|---|---|---|
| linear | 2252 / 450 B, 22% | 822 / 393 B, 1.0%, 3% | 0 | all |
| none | 1466 / 100 B, 39% | 822 / 250 B, 1.7%, 14% | 0 | all |
| knee32 | 1466 / 307 B, 28% | 822 / 393 B, 1.3%, 5% | 0 | all |
| knee16 | 1537 / 100 B, 34% | 822 / 250 B, 1.3%, 9% | 0 | all |
| local | 1466 / 307 B, 28% | 822 / 393 B, 1.0%, 5% | 0 | all |

No encode failed with `ErrClipping` and every encode decoded after both
simulators. The cost of `none` is capacity on photos with dark or
saturated areas, and on such photos some passwords find no configuration
at all (`ErrTooSmooth`, a clean refusal before any change): the 1-byte
encodes refused 15 of 900 BOSSbase trials against 9 with the mapping, 3
of 24 on the real photos (all on the dark photo of test 10), and on the
TV-at-night photo (test 13, capacity 250 -> 84 bytes) 4 of 5 passwords
tried for the real send. On the 12 BOSSbase covers near the clipping limit
(`clipping_test.go`), prepared without the mapping, 10 have no capacity
(they took 60-107 bytes with it); they are refused, not damaged.

Dark photos (sender fallback, no format change). The 6% rule counts
erased bytes over the whole stream, but a short message writes one
codeword into part of it, and only erasures inside the written codewords
spend parity. On the TV photo (test 13) the refused passwords had 7-8% of
the stream erased but at most 20% of the written codeword's parity. So when
no configuration passes the stream-wide rule, the encoder accepts one where
every written codeword has at most 25% of its parity erased (fewest
erasures first, then the smallest L); configurations that passed before are
unchanged. While settling, the locked plan is kept up to 35%. The receiver
derives the erasures from the segments either way. Results (20 passwords,
encode then two Go Channel passes, decode):

| Carrier | Before | After | Worst budget after 2 passes |
|---|---|---|---|
| Test 13 (TV at night), 1 / 28 / 60 / 84 B | 9 of 20 pass | 20 / 19 / 20 / 20 of 20 | 23-27% of parity |
| Test 10 (monitor), 1 / 28 / 60 / 84 B | 19 of 20 | 20 of 20 each | 25-35% of parity |
| 12 BOSSbase covers near clipping, 1 B, 10 passwords each | 2 covers usable | 5 covers usable, 41 of 120 encodes | every encode decoded |

The remaining refusals are carriers with too few usable coefficients for
even the smallest codeword. `Capacity` still uses the stream-wide rule, but
when it finds nothing it now trial-encodes the short buckets, so it can
report a short bucket the fallback reaches; it can still say 0 on carriers
where only some passwords fit (the CLI does not refuse at 0). The real
channel replay (20 trials per case, all cases including the unmapped ones)
decodes every trial.

Real channel. The replay data of the 8 sends 09-16 come from carriers
prepared with the mapping, so for unmapped carriers it is only a proxy.
Three real iPhone passes of carriers that had no mapping exist and are now
replay cases: test 10 (the dark photo the prototype failed before wet MCUs
existed), the probe of test 08, and a plain quality-75 photo sent again
(4-phone-2 -> 4-phone-3). With wet MCUs all of them decode, with the same
budgets as the mapped cases (worst trial 25 of 94 at 84 bytes, 29 of 112
at 200 bytes); their wet flags flipped in 2 MCUs each, against 0-29 for
the mapped sends. Applying the mapped sends' deltas to unmapped carriers
of the same photos (the proxy) also decodes in every trial.

Decision: no mapping. It is the only variant without the first-order
tell, and the real passes of unmapped carriers show the wet-MCU rule is
enough. The price is capacity on dark or saturated photos and more
password-dependent refusals there. `local` is the fallback (P_E 0.22 on
the pixel test, the capacity of the mapping); real sends of both are
prepared as tests 19-21 in steg-channel-test.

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
in a later version with a different domain string.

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

**Change counts in this section.** Every "Changes (median)" column below
was recorded with the encoder's own counter before it was fixed. The
counter left out the changes kept in junk MCUs, so it was short, never
high, whenever an encode left any, and exact otherwise. Each nsF5 twin was
given that recorded count, so it made fewer changes than the image it is
compared with, and its P_E is slightly too high. The twins were not run
again; the shortfalls are given under each table and are small next to the
differences the conclusions rest on, which stand.

| Payload | Changes (median) | P_E | P_E of nsF5 with as many changes |
|---|---|---|---|
| 1 byte | 1,014 | 0.076 | 0.071 |
| 10% of capacity | 1,021 | 0.057 | 0.052 |
| 25% | 2,035 | 0.011 | 0.011 |
| 50% | 3,977 | 0.002 | 0.003 |
| 100% | 5,044 | 0.001 | 0.004 |

  (Changes: the prototype's counter has the same flaw. This run kept no
  stego images; new encodes of a sample of its covers put the total about
  0.5%, 0.5%, 1%, 2% and 3% short for the five rows.)

- **Per change, the scheme is as detectable as nsF5.** The cost is the
  number of changes: in v1 any payload writes a whole codeword (2,040 bits, about
  1,000 changes), RS costs 1.78×, and there is no matrix embedding.
- **The channel does not hide it:** the recipient's copy scores the same.
  This was measured for the v1 prototype only; the Go tables below score
  the image as the sender writes it.
- **The ±1 random direction and the 2→3 rule are the least detectable of
  the rules tried**, and the low-frequency band beats high frequencies.
  The 2→3 rule leaves a simple trace (the |c|=3 : |c|=2 ratio), weaker than
  DCTR. Writing into the first L slots of each segment costs about 0.015
  in P_E against uniform positions.
- **The 8..247 range mapping alone** (v1, v2): DCTR barely sees it (P_E
  0.42), but the share of pixels at the extremes separates prepared photos
  with P_E 0.19 (98% of plain photos have pixels near 0 or 255). v3 drops
  the mapping ("Carrier pixel range (v3)").
- **Caveats:** idealized detector (same cover source and payload size);
  512×512 grayscale. At 1280 px a payload is spread over about 6× more
  coefficients; extrapolating, a short message would be near P_E 0.4
  (not measured).
- **Go encoders on the same covers** (the prototype's prepared covers,
  which carry the 8..247 mapping, so only the embedding differs; 9,714
  images ok in every row, same protocol as above). The nsF5 twin makes as
  many changes as the row, on random non-zero AC coefficients.

| Encoder | Payload | Changes (median) | P_E | nsF5 twin |
|---|---|---|---|---|
| Go v1 | 1 byte | 1,018 | 0.079 | 0.065 |
| Go v2 | 1 byte | 319 | 0.242 | 0.272 |
| Go v3 | 1 byte | 319 | 0.237 | 0.275 |
| Go v3, whole-segment order (not shipped) | 1 byte | 319 | 0.248 | 0.275 |
| Go v2 | 10% of capacity (82 B) | 852 | 0.053 | 0.073 |
| Go v3 | 10% | 852 | 0.051 | 0.075 |
| Go v3, whole-segment order | 10% | 852 | 0.057 | 0.077 |
| Go v2 | 25% (205 B) | 2,038 | 0.012 | 0.017 |
| Go v3 | 25% | 2,036 | 0.011 | 0.017 |
| Go v3, whole-segment order | 25% | 2,036 | 0.012 | 0.017 |

  (v1 on 9,703 images. Changes: counted again on the stored images, the
  medians are 1,022 for v1, 320 at 1 byte, 855 at 10% (857 for the
  whole-segment order) and 2,054 / 2,055 / 2,058 at 25%; the recorded
  totals are 0.2-1.3% short.) Short codewords are the big step (0.079 ->
  0.24
  at 1 byte). The slot order is not: v3's keyed order within blocks is
  within noise of v2 (split std 0.002-0.003), and even the whole-segment
  order, which spreads changes over all blocks, gains only 0.005-0.006,
  less than the prototype study's 0.015 estimate, at twice the RS budget
  on the real replay (see "Slot order (v3)"). The rows above use mapped
  covers; the shipped v3 end to end is the next table.

- **v3 end to end** (covers from v3's own `PrepareImage`, no range
  mapping; 9,732 images: 232 covers have capacity 0 and 234 refuse even
  1 byte). Those two counts overlap in 222 covers and describe the build
  that produced the table, one commit before the sender fallback ("Dark
  photos" under "Carrier pixel range (v3)"); with the fallback about a
  quarter of those covers take a short message. The image scored is the one the sender
  writes, with no channel pass after embedding. The pixel-extreme test is
  the share of decoded luma pixels at ≤ 4 or ≥ 251, one threshold fitted
  on half the images.

| Payload | Bytes (median) | Changes (median) | P_E | nsF5 twin | Pixel-extreme test |
|---|---|---|---|---|---|
| 1 byte | 1 | 319 | 0.236 | 0.275 | 0.500 |
| 10% of capacity | 67 | 811 | 0.073 | 0.103 | 0.499 |
| 25% | 169 | 2,014 | 0.030 | 0.044 | 0.499 |

  Changes: counted again on the stored images, the medians are 322 / 815 /
  2,046 (recorded 319 / 811 / 2,014; totals 1.2% / 1.5% / 2.5% short), and
  a stego image has on average 1.2% / 1.9% / 3.1% more changes than its
  twin.
  Only the 1-byte row has a fixed payload size. The 10% and 25% rows follow
  each image's own capacity (2 to 168 and 7 to 420 bytes), so each mixes
  the short codeword shapes with one or more full codewords (changes, 10th
  to 90th percentile: 462 to 2,053 and 503 to 3,172). Their P_E is an
  average over that mixture, not the value at the median change count; the
  same goes for the 10% and 25% rows on mapped covers.

  Controls: cover vs one more `Channel` pass 0.487 (P_FA 0.40, P_MD
  0.58: Go's `PrepareImage` output is close to, but not exactly, a fixed
  point of `Channel`); unmapped vs mapped covers 0.417 with DCTR and 0.190
  with the pixel-extreme test. So dropping the mapping removed the only
  first-order tell and did not change DCTR (1 byte: 0.236 against 0.237
  on mapped covers). The 10% and 25% rows are not comparable with the
  mapped rows: median capacity (`Capacity`, over all 10,000 covers) fell
  from 679 to 536 bytes, one codeword (822 to 679 over the images in the
  rows), so the same share is fewer bytes and fewer changes, and the nsF5
  twins moved the
  same way (0.075 -> 0.103, 0.017 -> 0.044). At the same number of
  changes the scheme stays somewhat more detectable than uniform nsF5.

- **Ideas, untested:** syndrome coding inside the RS layer;
  content-adaptive costs. (Keyed positions and local range mapping were
  tried in v3, above.)

## Robustness evidence

- `stegjpeg/replay_test.go` adds the coefficient changes the iPhone really
  made (sent -> received) to a new Go encode of the same carrier, and
  decodes. Set `STEGJPEG_CHANNEL_DIR` to run it. Cases: the 8 sends 09-16
  (carriers prepared with the old 8..247 mapping) and 3 real passes of
  unmapped carriers (10, 08, 4-3; see "Carrier pixel range (v3)"). It
  encodes 1 byte, the largest payload of each short bucket above the
  first (28, 60, 84 bytes) and the real message (200 bytes for 08 and
  4-3), each under its own password. v3, 20 passwords per case and size:
  all 1,000 encodes decode; on case 10 sizes over its capacity (107) and
  the passwords that find no configuration on that dark photo (half) are
  skipped. The parity-floor study above ran the same replay (v2) with
  28,000 more trials.
- Simulated passes (`stegjpeg.Channel`) in `stegjpeg_test.go`.
- A real send of a Go-made v1 image (test 17: 1,500 bytes in a 1280×960 photo)
  came back with 0.0003% of AC coefficients changed and decoded intact.
  A v2 image (test 18: 59 bytes in one 96 + 76 codeword, 672 changes)
  came back with 0.0014% of AC coefficients changed and decoded intact.
  Tests 19-22 (v3) all decoded intact after a real iPhone send. Worst RS
  budget per codeword, before -> after the send:

  | Test | Carrier | Codewords | Budget |
  |---|---|---|---|
  | 19 | sky photo, no mapping, 1 short codeword | 120 + 94 | 8 -> 17 of 94 |
  | 20 | TV at night, no mapping | 96 + 76 | 8 -> 16 of 76 |
  | 21 | sky photo, `local` mapping | 120 + 94 | 5 -> 15 of 94 |
  | 22 | tiles, no mapping, 1,004 bytes | 8 × (143 + 112) | 6 -> 8 of 112 |

  The phone changed 0.09-0.42% of the luma coefficients.
- Carriers near the clipping limit: `stegjpeg/clipping_test.go`
  (`STEGJPEG_CLIP_COVERS`), on the 12 BOSSbase covers where the prototype
  refused a 1-byte payload. With v1 (one full codeword, ~1,000 changes) 3
  of them refused 1 byte under every password tried, 3 more under some,
  and `Capacity` reported 0 for 8. With v2 (~300 changes) all 12 take
  1 byte under all 3 passwords, and their `Capacity` is 60-107 bytes. On
  the real 1280 px carriers `Capacity` is unchanged (full codewords).
  v3 on the same (mapped) covers: the same. Prepared again without the
  mapping, 10 of the 12 have no capacity and are refused; the other two
  take 28 and 60 bytes.
- Decode time on a 1280×960 image (idle 32-thread machine): v2 43-53 ms,
  v1 45-58 ms, for right and wrong passwords and payloads from 1 to 300
  bytes; about half is Argon2id. Trying the 4 short buckets in each of the
  36 configurations adds no measurable time.

## Steam avatar channel

`steg encode --channel steam` writes a Steam profile avatar. It is a second,
much simpler scheme in the same package (`stegjpeg/steam.go`), with its own
format; nothing above applies to it except the frame (length XOR mask,
16-byte salt, AES-256-GCM) and the Argon2id key derivation.

**The channel.** Steam stores an avatar as a 184×184 baseline JPEG, IJG
quality 90, 4:4:4, and re-encodes every upload, also a file that already
has exactly that form. Measured by uploading an avatar in which 9,940 of
the 40,111 nonzero AC coefficients had been moved by ±1 and comparing what
Steam serves back (`_full.jpg`) coefficient by coefficient:

| Quantization step | Nonzero coefficients changed by Steam | Zeros changed |
|---|---|---|
| 2 | 55% | 26% |
| 3 | 32% | 16% |
| 4 | 21-33% | 10-13% |
| 5 | 11-19% | 2-10% |
| 7-9 | 3-8% | 1.5-3% |
| 10-12 | 2-4% | 0-1% |
| 13 and up | 0-2% | 0-0.5% |

Almost every change is ±1. The DC coefficients move in 55-73% of the
blocks, so they are not used. 85% of the ±1 changes made before the upload
came back intact.

**Clipping is nearly all of the remaining error.** In a simulated pass
(libjpeg, quality 90, 4:4:4) of an image carrying 2.5 KB in the
coefficients with step ≥ 13, 1,268 of the 1,295 parity errors were in the
375 blocks (of 529) with 20 or more samples at 0 or 255 after decoding;
the other 154 blocks had 27 between them. With the carrier's pixel range
mapped to 12..243 before encoding the same payload came back with at most
2 wrong bytes per 255-byte codeword instead of 54.

**Scheme.**

1. *Carrier* (`PrepareSteam`): centre crop to a square, scale to 184×184
   (Catmull-Rom), map every RGB sample v to 12 + v·231/255, encode as Steam
   does (JFIF YCbCr, 4:4:4, IJG quality 90 tables). The package has its own
   forward DCT for this because `image/jpeg` always writes 4:2:0.
2. *Positions*: every AC coefficient whose quantization step is ≥ 13, in
   the three components: 27 per luma block and 53 per chroma block, 70,357
   in all. They depend only on the tables, never on the picture, so the
   receiver cannot lose sync. Their order is a ChaCha8 Fisher-Yates shuffle
   keyed by SHA-256(blocks key ‖ domain string).
3. *Bits*: a stream bit is the parity of its coefficient. A wrong parity is
   fixed by moving the coefficient one step towards zero, or to ±1 at
   random if it is zero.
4. *Stream*: the frame of the WhatsApp mode (4-byte masked length, salt,
   ciphertext and tag, random padding) cut into RS(255, 191) codewords,
   written one after the other. The decoder reads the first codeword, takes
   the length from it and reads as many more as the frame needs.
5. *Capacity*: 34 codewords, 34 · 191 − 36 = 6,458 bytes, for every picture
   and password.

`decode` recognises a Steam avatar by its form (`IsSteamCarrier`: size,
sampling, tables) and tries this scheme first, then the WhatsApp one.
`encode` also passes the result through `SteamChannel`, a simulation of the
re-encoding, and refuses to write an image that does not decode from it, or
that needs more corrected bytes than half of what Reed-Solomon can correct.
That limit is a total over the codewords (16 bytes per codeword on average,
of 32 correctable), not a limit on each one. The simulation reproduces
clipping damage only: it changes a coefficient that carries the stream only
in a block with samples clipped at 0 or 255. So "0 bytes to correct" means
no clipping damage, not that the real re-encoding will leave none.

**Real uploads.** The scheme was checked on real uploads, which decoded
using about a twentieth of the error correction available. The
simulation (`SteamChannel`, or libjpeg at quality 90) is not Steam's
encoder, whose output differs from libjpeg's in 1-4% of the coefficients of
the same input, and the simulation does not model that difference.

**Limits.**

- *Detectability is not a goal.* The carrier has no sample near 0 or 255,
  which is what "Carrier pixel range (v3)" removed from the WhatsApp mode
  because a histogram test finds it, and the parities of 70,357 known-step
  coefficients carry the payload. Anyone who suspects the mode can test for
  it; only the password protects the content.
- *Near-full payloads on harsh pictures.* The mapping leaves 12 levels of
  headroom. On a synthetic picture with pure red, blue, black and white
  areas and hard edges, a full carrier (6,458 bytes, about 35,000 changes)
  still clips enough in the saturated areas to exceed the margin; 2.5 KB on
  the same picture survives two passes (`TestSteamRoundTrip`). `encode`
  catches this with the simulated pass.
- *The picture changes.* Contrast drops slightly (black becomes 12) and the
  changes add grain: about 5,900 changed coefficients per KB of payload.
- *One channel recipe.* If Steam changes the size, quality or sampling of
  avatars, `IsSteamCarrier` stops matching what it serves and the constants
  need another look. Other sizes Steam derives from the avatar
  (`_medium.jpg`, 64 px; 32 px) are resampled and carry nothing.

