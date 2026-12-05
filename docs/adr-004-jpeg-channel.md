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
   - The sender picks the smallest L whose capacity holds the payload (ties
     go to the larger capacity), among the configurations where segment
     shortfall erases at most 6% of the stream bytes.
   - The receiver tries all 36 configurations.
5. **Error correction.** The stream bytes go through a keyed permutation
   into Reed-Solomon (255, 143) codewords over GF(256): 112 parity bytes,
   generator roots alpha^0..alpha^111, polynomial 0x11d. A damaged segment
   is spread over many codewords. The decoder handles errors and erasures
   (Berlekamp-Massey started from the erasure locator, Chien search,
   Forney) and corrects any mix with 2*errors + erasures <= 112.
   - A byte is erased when any of its bits is past its segment's count.
   - Codeword 0 starts with the length, so the receiver knows how many
     codewords follow.
6. **Frame and crypto.** The frame is `[len XOR mask (4)][salt (16)][AES-256-GCM(payload) + tag (16)]`,
   padded with random bytes to whole codewords. The overhead is 36 bytes.
   - `Argon2id(password, salt0, t=2, m=64 MiB, p=4, 68 bytes)`, the
     parameters of the PNG mode, with the fixed salt
     `salt0 = SHA-256("github.com/pableeee/steg jpeg-channel v1 argon2id")[:16]`.
   - Its output gives: a layout key (from which SHA-256 derives the block
     key and the byte-permutation key), a 32-byte AEAD master key, and the
     4-byte length mask.
   - AEAD key = HKDF-SHA256(master, per-image random salt, info). The nonce
     is zero, which is safe because the key is unique per salt. The
     additional data is the masked length.
   - The receiver accepts a payload only if GCM authenticates it.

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
- **No deniable layers and no sender authentication** in v1. The CLI rejects
  `--deniable`, `--decoy-input` and `--auth-key` together with `--channel`.
- **Detectability is unmeasured.** A separate study is running. Visible
  features include:
  - the 8..247 pixel range of a prepared photo;
  - junk MCUs left clipping on purpose;
  - ±1 changes concentrated in low-frequency luma;
  - a stream length that follows the payload (no padding buckets: the
    smallest L that fits is used, and only whole codewords are written).
- **Payload length.** The length field is XOR-masked with a password-derived
  constant. Two images under the same password therefore have masked lengths
  whose XOR is the XOR of the real lengths. Reading the stream needs the
  password anyway.
- **The same password gives the same block permutation** across images (a
  consequence of the fixed Argon2id salt). That matters only to someone who
  already has the password.

## Robustness evidence

- `stegjpeg/replay_test.go` adds the coefficient changes the iPhone really
  made (sent -> received, for each of the 8 real sends) to a new Go encode
  of the same carrier, and decodes. Set `STEGJPEG_CHANNEL_DIR` to run it.
  With 20 encodes per case, all 160 decode. Results are in the README.
- Simulated passes (`stegjpeg.Channel`) in `stegjpeg_test.go`.
