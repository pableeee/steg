# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Commands

```bash
# Build the CLI binary
make build

# Run all tests
make test

# Run a single test
go test ./steg/ -run TestEncode

# Regenerate mocks (after changing cipher/cipher.go or cursors/cursor.go interfaces)
make mocks
```

## Architecture

**Steg** is a Go steganography tool that hides encrypted data in PNG images by modifying the least-significant bits (LSB) of the R, G, and B color channels in a pseudorandom pixel sequence.

### Layouts

There are two on-image layouts and nothing in the image records which one is used; `Decode`/`DecodeParallel` derive the keys once and try group 0, group 1, then full (the HMAC decides). Design and threat model: `docs/adr-002-deniable-layers.md`.

- **Grouped (opt-in: CLI `--deniable`, implied by `--decoy-input`)** — `EncodeDeniable`, `EncodeDeniableParallel`, `EncodeLayers`, `EncodeLayersParallel`. After the salt pixels, `cursors.PixelGroups` shuffles the remaining pixels under ChaCha8 keyed by SHA-256("github.com/pableeee/steg/v3 pixel groups" ‖ salt) (public) and cuts them in half; each payload is its own stream over one group, ordered by `cursors.ShuffleGroup` with its own `orderKey`, container starting at stream bit 0 (no pixel shared with the salt or the other group). A single payload goes to a random group; `EncodeLayers(decoy, hidden)` puts the decoy in a random group and the hidden payload in the other, so a single payload and a decoy are indistinguishable. **Both groups are always written with streams of the same length** (`encodeGrouped`): a single payload's other group gets chaff (`chaff()`: a random block of the payload's block length written by the same `writeStream`/`writeStreamParallel` under keys from `crypto/rand`, which no password derives, so it never decodes); with two layers the hidden block is padded with random bytes to the decoy's length. The decoy is never padded beyond its own bucket (its holder sees its real length, so an oversized block would prove a hidden layer), hence the rule that the decoy's `paddedSize` be ≥ the hidden payload's, sender tag included (`checkLayerBuckets`; `CheckLayers` exported for the CLI, which checks before prompting). Chaff doubles a single payload's changed pixels, and a group is half the carrier, which is why this layout is not the default (ADR-002, design decision 5); the full layout writes none. Capacity per payload: `DeniableCapacityBytes`/`DeniableCapacityForDims` (smaller group, minus `LayerOverhead` = 40). Exactly one or two layers.
- **Full (default)** — `Encode`, `EncodeParallel`: the layout of master before ADR-002, same names and behavior. The pipeline below. Capacity: `CapacityBytes`/`CapacityForDims` (minus `Overhead` = 56).

Internally a container location is a `stream{order, start}` (`steg.go`): `fullStream(order)` starts at bit 128, `groupStream(group, keys)` at bit 0. `writeStream`/`readStream` (`encode.go`/`decode.go`) and `writeStreamParallel`/`readStreamParallel` (`parallel.go`) take a `stream`; `prepareSalt` writes or reads the salt and returns the unfinished order, `prepareOrder`/`prepareEncode`/`prepareDecode` finish it for the full layout (tests use them as the reference). **Orders are built lazily and only as far as needed** (format unchanged): Fisher-Yates step i only touches `order[i]` and a later element, so after t steps `order[:t]` is final. `cursors.Shuffler` runs steps on demand; `cursors.Partition` is `PixelGroups` in place (group 0 needs half the partition steps, group 1 all). Encoders shuffle only the pixels their container reaches (`prepareFullEncode`; `encodeGrouped` shuffles each group in place up to `pixelsFor(containerEnd(...))`) and run the public partition concurrently with Argon2id (it depends only on the salt). `decode` prepares group 0 concurrently with Argon2id, and `tryStream` shuffles first only the pixels of the 4-byte length field (`peekLength`), extending to the container end only if the length is plausible, so a wrong layout costs a few pixels, not a group shuffle; the full-layout try rebuilds the unshuffled order with `NewPixelOrder` because the partition shuffled it in place. `TestShufflerMatchesReference` and `TestPartitionMatchesPixelGroups` pin the equivalence with the complete shuffles. `uniform` skips the threshold division for draws ≥ n (always accepted, since the threshold is below n), which leaves the accepted values unchanged and makes each step about 20% cheaper. `TestPixelGroupsGolden` pins the grouped order and `steg/testdata/v3_32x32_3ch_1bit_layers.rgba` is a two-layer fixture.

### Core pipeline (full layout, encode direction)

```
(width, height, bitsPerPixel) → k = ceil(128 / bitsPerPixel)
                ↓
        NewPixelOrder: row-major pixel list, first k Fisher-Yates steps driven by
        ChaCha8(publicOrderKey) → public salt pixels points[:k]
                ↓
        crypto/rand → randomSalt (16 B) → written in plaintext to bits 0–127 (in points[:k])
                ↓
        Password + randomSalt → Argon2id(t=2, m=64MiB, 84 B) → encKey (16 B) + macKey (32 B) + nonce (4 B) + orderKey (32 B)
                ↓
        FinishPixelOrder: Fisher-Yates steps k..N−1 driven by ChaCha8(orderKey) → full order
                ↓
        RNGCursor over the order → CipherMiddleware (AES-128 CTR, encKey + nonce; starts at bit 128)
                ↓
        CursorAdapter (Cursor → io.ReadWriteSeeker)
                ↓
        buildPaddedPayload → [4B real-length][real-payload][random padding], paddedSize bytes:
        max(MinPaddedBlock = 64, nextPowerOfTwo(4 + len)), or capacity + 4 (full fill) if that bucket does not fit
                ↓
        container.WritePayload → [encrypted container-length][encrypted padded block][encrypted HMAC-SHA256(macKey)]
        (stream ends after the tag; later pixels keep their original values)
```

Every encode write (salt, sequential and parallel payload) uses LSB matching at 1 bit per channel (±1 in a random direction, `crypto/rand`-seeded ChaCha8, independent of the keys) and replacement at 2–8 bits. Decoders read the same bits either way, and accept any container length ≤ capacity + 4, so neither change altered the format. Output is not reproducible.

On-image layout (stream bit b lives in pixel `order[b / bitsPerPixel]`):

| Bits | Size | Cipher | Field |
|------|------|--------|-------|
| 0–127 | 16 B | none (plaintext) | randomSalt |
| 128–159 | 4 B | AES-CTR payload | container length (LE uint32) |
| 160–191 | 4 B | AES-CTR payload | real payload length (LE uint32) |
| 192–… | N B | AES-CTR payload | real payload bytes |
| …–… | P B | AES-CTR payload | random padding (to the `paddedSize` bucket) |
| …–(…+256) | 32 B | AES-CTR payload | HMAC-SHA256 tag |

Pixel order: `publicOrderKey = SHA-256("github.com/pableeee/steg/v2 salt positions")`. Fisher-Yates step i swaps `points[i]` with `points[i + uniform(N−i)]`, where `uniform` is rejection sampling over raw `ChaCha8.Uint64()` output (never `rand.Rand.IntN`/`Shuffle`, whose algorithms are not a format contract). The order is generated over `[0,Dx)×[0,Dy)` and offset by `Bounds().Min` on access. The salt pixels depend only on the image settings; everything after them depends on Argon2id output, so guessing a password costs a KDF call. The last salt pixel can also hold the first container bits (≥128). `TestPixelOrderGolden` pins the order: any change to `cursors/order.go` is a format break. Carriers with fewer than k pixels are rejected.

Decoding reverses the pipeline: builds the public prefix, reads the 16-byte plaintext salt from bits 0–127, runs Argon2id(pass, salt) to recover all keys and finish the order, then decrypts and verifies the payload via `container.ReadPayload`, and strips the real-length prefix via `extractRealPayload`.

### Package responsibilities

- **`steg/`** — Top-level encode/decode orchestration for both layouts (`layers.go`: `Layer`, `EncodeLayers`, `encodeGrouped`; `encode.go`: `Encode`, `EncodeDeniable`, `writeStream`; `decode.go`: `Decode`, layout trial in `decode`, `readStream`); `validateCarrier`/`validateSettings` in `steg.go` are the single check (carrier type, bitsPerChannel 1–8, channels 1–3, ≤ `cursors.MaxPixels` pixels, ≤ 4 GiB capacity) that every entry point runs before touching a pixel; `steg.go` derives all keys via `deriveMainKeys` (Argon2id) and handles the salt in `prepareSalt`, the only place any path writes or reads it; the full order comes from `prepareEncode`/`prepareDecode` (salt + KDF + `FinishPixelOrder`), the grouped orders from `PixelGroups` + `groupStream`, built once in `encodeGrouped` and `decode` for both the sequential and the parallel writers/readers; `forensics.go` (`PublicGroups`, `LayerFootprint`) exposes, read-only, what an adversary can compute about an image's layout, for `cmd/stegbench`; `buildPaddedPayload(payload, reserve, capacity)` (capacity of the layout in use; `reserve` = sender-tag bytes) / `extractRealPayload` handle padding, whose length comes from `paddedSize` (power-of-two bucket ≥ `MinPaddedBlock` = 64, exported so `cmd/stegbench` enumerates the same buckets, else full fill). The floor is small because every short message pays it and detectability follows the embedding rate (below 64 the 52 bytes of salt, length and tag dominate, so going lower buys almost nothing). `cursorOptions(order, bitsPerChannel, channels, write)` adds `cursors.WithLSBMatching()` when `write` is true: every encode path passes true, every decode path false. `DeniableCapacityBytes` / `DeniableCapacityForDims` (grouped, per payload), `CapacityBytes` / `CapacityForDims` and the `LayerOverhead` / `Overhead` constants are the single source of truth for capacity — never reimplement the arithmetic elsewhere, or callers will drift from the encoder and build payloads it rejects.
- **`steg/auth.go`** — Optional deniable sender authentication (`docs/adr-003-deniable-sender-auth.md`). `EncodeAuth`/`EncodeAuthParallel` (full), `EncodeDeniableAuth`/`EncodeDeniableAuthParallel` (grouped) and `EncodeLayersAuth`/`EncodeLayersAuthParallel` (decoy + hidden; only the hidden layer is tagged) take a `SenderAuth{Sender X25519 priv, Recipient X25519 pub}` and pass it to `encodeGrouped` / `encodeFull` (the bodies of the plain entry points, called with `auth == nil`). The main layer (the single payload or the hidden one, the last in `encodeGrouped`'s list) reserves `AuthTagSize` = 16 padding bytes via `buildPaddedPayload(…, reserve, …)` and gets `HMAC-SHA256(HKDF(X25519 ss, salt, info‖S_pub‖R_pub), payload)[:16]` right after the payload once the salt exists (`mainKeys.salt`, set by `deriveMainKeys`). `DecodeAuth`/`DecodeAuthParallel` reuse `decodePadded` (the body of `Decode`/`DecodeParallel`, trying every layout and returning the padded block and salt) and ask a `Verifier` (`Senders{Recipient, Candidates}` or `*SenderAuth`) for the matching key index, −1 if none — not an error. No format change: the tag is padding to every other decoder. `DeniableAuthCapacityBytes` = `DeniableCapacityBytes` − 16, `AuthCapacityBytes` = `CapacityBytes` − 16. New functions rather than options because `Encode`/`Decode` are used as function values.
- **`sshkey/`** — `ssh-ed25519` keys for sender authentication: `ParsePrivateKey` (passphrase callback for encrypted keys), `ParseAuthorizedKeys`, `FetchGitHubKeys` (base URL injectable for tests), Ed25519 → X25519 conversion (`math/big` for the public map, on-curve check), fingerprints. Conversion vectors in its tests were computed with `filippo.io/edwards25519` outside the module; steg does not depend on it. The CLI side is `cmd/steg/auth.go` (`--auth-key`, `--to`, `--to-github`, `--from`, `--from-github`, `--allow-unverified`, `STEG_SSH_PASSPHRASE`; `githubBaseURL`/`githubClient` are overridden in tests).
- **`steg/container/`** — Payload framing. Writes `[encrypted 4-byte length][encrypted data][encrypted HMAC-SHA256 tag]`. `ReadPayload(r, hashFn, maxPayload)` verifies the HMAC-SHA256 tag keyed with `macKey`; a wrong password causes tag verification failure. `maxPayload` bounds the length field before it sizes an allocation — that field is decrypted but not yet authenticated when read, so a wrong password otherwise yields an arbitrary uint32.
- **`cursors/`** — Pixel order plus three components that compose:
  - `order.go`: `NewPixelOrder` / `FinishPixelOrder` — the format-defining ChaCha8 Fisher-Yates order (see above); `PixelGroups` / `ShuffleGroup` — the grouped layout's public partition and per-layer order (copies; inputs are not modified; the reference for tests); `Shuffler` / `Partition` — the same shuffles run lazily and in place, used by the encoder and decoder.
  - `rng_cursor.go`: walks a `[]uint32` order of pixel indices (`WithSharedPoints`; row-major if none) with byte-level `ReadByte/WriteByte`, reading and writing the `Pix` bytes of `*image.RGBA` / `*image.NRGBA` directly (no `At`/`Set`, no cache, no flush). Any other image type fails with `ErrUnsupportedImage`, because color conversion would destroy hidden bits. Capacity = `len(order) × bitsPerPixel`. `WithLSBMatching` makes `WriteByte` use `writeByteMatching` (±1 at random when bit 0 must change; 0 only up, 255 only down) with a per-cursor ChaCha8 seeded from `crypto/rand` in `NewRNGCursor`; it is ignored when bitsPerChannel > 1 (plain replacement).
  - `adapter.go`: Wraps the `Cursor` interface into `io.ReadWriteSeeker`.
  - `middleware.go`: Decorator that transparently encrypts/decrypts bytes passing through the cursor via `cipher.EncryptByte`/`DecryptByte`.
- **`cipher/`** — AES-128 counter-mode stream cipher (uint32 block counter: seeking past 64 GiB is an error, never a wrap); exposes `EncryptByte`/`DecryptByte` and `Seek()` for random access within the keystream. Bit-level XOR is an internal implementation detail of `processBit`, not exposed in the `StreamCipherBlock` interface. Accepts a pre-derived 16-byte `encKey` and a 4-byte nonce; returns an error if key setup fails.
- **`cmd/steg/`** — Cobra CLI with `encode`, `decode`, `capacity`, `detect` (steganalysis via `steg/analysis`), and `test-visual` subcommands; handles PNG, BMP, and TIFF I/O. `encode` uses the full layout; `--deniable` selects the grouped one (`EncodeDeniable`); `--decoy-input` (implies `--deniable`) with `--decoy-password` / `STEG_DECOY_PASSWORD` / a prompt (`resolveDecoyPassword`, sharing `resolveSecret` with `resolvePassword`) adds a decoy via `EncodeLayers`; a decoy in a smaller padding bucket than the payload is rejected before any prompt (`checkEncodeSizes` → `steg.CheckLayers`). `capacity` prints both layouts. `test-visual` fills carriers in the full layout. Carriers with any non-opaque pixel are rejected. `encode` rejects unknown output extensions, writes to a temporary sibling, decodes that file with the same path `decode` uses, and only renames it onto the output if every payload (main and decoy, `[]layerCheck`) round-trips and, with `--auth-key`, the main payload's sender tag verifies (`--auth-key` works in every layout; with a decoy it tags the main, hidden payload only). `decode` writes its output as a 0600 temp file renamed into place. `cmd.SilenceUsage` is set in every `RunE` so only flag errors print usage.
- **`steg/analysis/`** — Chi-square and RS steganalysis (`Analyze`, `ChiSquare`, `RSAnalysis`); the only implementation, shared by `steg detect` and `cmd/attack1`. Also a trained detector, which `steg detect` does not run: `spam.go` (`SPAM`: second-order SPAM features, T = 3, 686-D, one 8-bit plane), `ensemble.go` (`TrainEnsemble` / `Predict` / `Votes`: FLD ensemble with random subspaces and bootstrap, defaults L = 51, d_sub = 300, ridge 1e-4·tr(S_W)/d_sub, no out-of-bag search; deterministic for a given seed despite parallel training), `linalg.go` (Cholesky solver), `residuals.go` (`MaskedResiduals`: first- and second-order residuals on the whole plane, histogrammed only at masked centre pixels, 135-D; for comparing pixel groups of one image). Plain Go, no new dependency.
- **`cmd/stegbench`** — Steganalysis benchmark: per cover, embeds simulated replacement / matching or the real encoder (`-methods tool`, which runs `steg.Encode` so its rates and buckets stay comparable with the published results; ~64 MiB per worker for Argon2id) at given rates in bpp, trains/tests the SPAM ensemble over half/half splits by image, and reports P_E plus chi-square and RS flag rates. `-methods grouped` runs `steg.EncodeDeniable` the same way (payload's own stream + salt in the rate; the chaff shows in `chg`). Seeded and reproducible except `tool` and `grouped` rows. BOSSbase 1.01 lives at `~/datasets/bossbase/extracted/BOSSbase_1.01`; the default full run takes about 80 s and 1.8 GB on the 32-thread dev machine, `-n 500` for quick checks. Results are in README "Steganalysis" and `docs/attack-analysis.md` Attack 1. `-layers` switches the question to deniability: the negative class is a decoy-only grouped encode (`steg.EncodeDeniable`, built per hidden size) instead of the cover, and each row's positive class is `steg.EncodeLayers` with the same decoy plus a hidden payload of one `-hidden` size (bytes or `max` = a whole group); `-decoy` is bytes, `max` or `match` (default: the row's hidden size, since the encoder rejects a decoy in a smaller bucket than the hidden payload); `-methods`/`-rates` are ignored. `planLayers(w, h, hidden, decoy)` gives both lengths and the hidden layer's block and rate (stream = `LayerOverhead` − 4 + block, no salt of its own). `-features` (layers only; `attack.go`) picks the attackers, one row each per hidden size, all on the same embedded images: `spam` (whole plane, default; its seeds and labels are those of the plain `-layers` run), `group` (public partition from the salt via `steg.PublicGroups`, masked residuals of the two groups ordered by noisiness) and `decoy` (decoy password known: `steg.LayerFootprint` gives the decoy's group and pixels; other group vs the rest of the decoy's group). A cell is (hidden size, feature set): `embedKey()` seeds the embedding, `key()` adds `/<feature>` for non-spam rows. A full 10k run with `spam` alone takes about 21 min, with all three about 33 min on 16 workers (Argon2id dominates) and ~5 GB; results in README "Deniability" / "Group-aware attackers" and ADR-002.
- **`cmd/attack1`, `cmd/attack4`** — Attack tooling for `docs/attack-analysis.md`: steganalysis report over `steg/analysis`, and a dictionary attack that calls `steg.Decode` per candidate. Both use library APIs only, so they cannot drift from the format.
- **`mocks/`** — Generated mocks for `cipher.StreamCipherBlock` and `cursors.Cursor` interfaces.
- **`testutil/`** — `MemReadWriteSeeker`: in-memory `io.ReadWriteSeeker` used in tests.

### Capacity and channels

`NewRNGCursor` defaults to `R_Bit`. The `channels` parameter controls which channels are active: 1 = R only, 2 = R+G (adds `UseGreenBit()`), 3 = R+G+B (adds `UseBlueBit()`). The `bitsPerChannel` parameter (1–8) controls how many LSBs per channel are used. Image capacity in bits = `width × height × channels × bitsPerChannel`.

The `cursorOptions(points, bitsPerChannel, channels, write)` helper in `steg/steg.go` builds the option slice used by every encode and decode path (`write` enables LSB matching).

Chunk alignment for parallel operation: `lcm(8 bits/byte, channels × bitsPerChannel bits/pixel) / 8` bytes per aligned chunk boundary. With defaults (3 channels, 1 bit/ch) this is 3 bytes = 8 pixels; values change with different settings.

That alignment only makes chunk *sizes* pixel-aligned. In the full layout the payload also starts at bit 160 (16-byte salt + 4-byte length), and 160 is not a multiple of `bitsPerPixel` when `bitsPerPixel` is divisible by 3 — including the default of 3. In the grouped layout it starts at bit 32 (after the length field). `firstChunkShiftAt(bitsPerPixel, headerBits)` in `steg/parallel.go` (`firstChunkShift` is the full-layout case) shifts the first chunk by the remainder so every later boundary lands on a pixel boundary; `TestFirstChunkShiftGrouped` covers the grouped case. Without it two workers read-modify-write the same boundary pixel and one silently discards the other's bits, producing an image that fails MAC verification. With aligned chunks each worker owns whole pixels and writes disjoint `Pix` bytes, which is why the parallel path needs no lock (a lock per access would not fix misalignment anyway: the read-modify-write *sequence* is not atomic). `TestChunkBoundariesArePixelAligned` guards the invariant arithmetically, because the race window is too narrow for a round-trip test to catch reliably.

