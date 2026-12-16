# ADR-002: Deniable layers

Status: accepted and implemented. Grouped layout (disjoint pixel groups, fixed
50-50 split), opt-in with `--deniable` and implied by `--decoy-input`; the
whole-carrier (full) layout stays the default; exactly two layers (decoy and
hidden).

## Goal

One carrier, two payloads, each under its own password: a decoy and the real
payload. Under coercion the owner hands over the decoy password; nothing in the
image proves a second layer exists, and `steg decode` reads each layer with its
own password, without flags.

## Threat model

The adversary has the image and the decoy password, and may know the tool and
its format. With the decoy keys they can compute exactly which pixels the decoy
wrote. They do not have the cover image.

Deniability then reduces to one question: can they tell that pixels outside the
decoy's set were modified? That is steganalysis of the hidden layer alone, at
the hidden layer's embedding rate. Deniability is never better than the
hidden layer's undetectability. Against a whole-image detector it is no worse
either. Before chaff, an adversary who used the decoy keys did better: the
rest of the decoy's group was an untouched reference from the same cover (see
"Measured: group-aware attackers"). Chaff removes the difference between the
two classes altogether (see "Chaff and symmetric layer sizes").

Three things must not leak on top of that:

- Format: each layer must be byte-for-byte a valid stream for its password,
  with no flag, count or version that differs between one-layer and two-layer
  images.
- Layout: the layout a decoy is found in must be the layout any image is found
  in. If only layered images used the grouped layout, a decoy found in a group
  would itself be the evidence: "you used decoy mode, give me the other
  password". This is why single payloads can be written in the grouped layout
  too (`--deniable`), and why a VeraCrypt outer volume always has room for a
  hidden one. The layout is opt-in, so this holds only among images written
  with it (see design decision 5).
- Encoder choices: anything the encoder decides (which group, retries) must
  depend only on values the adversary cannot compute, or be uniformly random
  in both cases.

## v1: shared salt, retry until layers do not collide (rejected)

The first implementation kept the format unchanged. All layers used one random
salt, so they agreed on the public salt pixels, and each password got its own
Argon2id keys and its own pixel order over the whole carrier. The encoder wrote
the layers in turn into a scratch copy, read every layer back, and retried with
a fresh salt when one was damaged, up to 32 salts.

### Where layers collide

Two sources, for a pair of layers each writing m pixels after the salt, in a
carrier of N pixels at bpp bits per pixel:

1. Random overlap. The orders are independent, so about m²/N pixels are written
   by both layers. A shared pixel survives only if both layers want the same
   bits in all its slots: probability 2^−bpp.
2. The last salt pixel. When 128 is not a multiple of bpp, the first container
   bits of every layer land in the same pixel, at the same slots
   (bpp − 128 mod bpp of them). Each must agree, probability 1/2 per slot.

So one attempt succeeds with probability about

    p = exp(−m²/N · (1 − 2^−bpp)) · 2^−(bpp − 128 mod bpp)   (second factor only if 128 mod bpp ≠ 0)

### Measured

40 encodes of a decoy plus a hidden payload of the same size per row, noise
carriers, 1 bit per channel:

| Carrier | bpp | Payload (each) | Model p | Measured p | Encodes failing (32 attempts) |
|---|---|---|---|---|---|
| 256² | 3 | 20 B | 0.193 | 0.204 | 0/40 |
| 256² | 3 | 200 B | 0.000 | 0.000 | 40/40 |
| 512² | 3 | 20 B | 0.394 | 0.417 | 0/40 |
| 512² | 3 | 1000 B | 0.000 | 0.000 | 40/40 |
| 512² | 1 | 20 B | 0.295 | 0.278 | 0/40 |
| 512² | 1 | 200 B | 0.000 | 0.000 | 40/40 |
| 1024² | 1 | 20 B | 0.737 | 0.769 | 0/40 |
| 1024² | 1 | 200 B | 0.074 | 0.079 | 4/40 |
| 1024² | 3 | 4000 B | 0.000 | 0.000 | 40/40 |

The model matched, and it ruled v1 out: it worked only for messages that fit
the 64-byte block, because the overlap grows with the square of the payload.
Steering free padding bits to agree would at most halve the rigid part of each
stream (length fields, payload and the 32-byte tag cannot be steered).

## Decision: disjoint pixel groups

Make collisions impossible instead of unlikely.

1. **Public partition.** After the k salt pixels, the remaining pixels are
   shuffled with Fisher-Yates under ChaCha8 keyed by
   SHA-256(`"github.com/pableeee/steg/v3 pixel groups"` ‖ salt) and cut in the
   middle: group 0 is the first ⌊r/2⌋, group 1 the other ⌈r/2⌉
   (`cursors.PixelGroups`). It depends on the salt so it differs per image;
   cutting a spatial split (top/bottom) instead would give the groups visibly
   different content and make one easier to analyse.
2. **Secret order within a group.** A layer's group is shuffled again under its
   own `orderKey` (`cursors.ShuffleGroup`), so which pixels of the group are
   touched still costs an Argon2id call to compute.
3. **Own stream per layer.** Each layer's container starts at bit 0 of its
   group's order: no layer shares a pixel with the salt or with the other
   layer (this also removes v1's shared last-salt-pixel slot).
4. **Fixed 50-50 split.** The cut point must be known to every decoder. If it
   depended on the payload sizes, the decoy's decoder would learn it, and a cut
   that leaves the decoy's group small would announce a large other layer. A
   fixed split says nothing. Both groups are given the capacity of the smaller
   one, so a payload fits whichever group it lands in.
5. **Grouped is opt-in.** `--deniable` writes a single payload in the grouped
   layout, and `--decoy-input` implies it; without either, `encode` uses the
   full layout, as before this ADR (library: `EncodeDeniable` / `EncodeLayers`
   against `Encode`). Full-layout images offer no deniability.

   The first version of this ADR made grouped the default for every encode,
   which is what the layout argument in the threat model asks for. It was
   reversed once chaff was measured: every single-payload image would pay
   half the capacity and twice the changed pixels (below) for a property most
   encodes do not need.

   What the reversal gives up: whoever decodes a decoy learns that the image
   is in the grouped layout, and that the owner asked for it. The image still
   does not show whether that was `--deniable` (payload plus chaff) or
   `--decoy-input` (decoy plus hidden), so "is there a second layer?" stays
   unanswered, but "why did you choose the deniable layout?" can now be asked.
   The anonymity set is the images written with `--deniable`, not all images.
   A user who wants the original property uses `--deniable` for every image.
6. **Random group assignment.** A single payload goes to a group chosen by a
   fair coin. With two layers, the decoy also goes to a random group and the
   hidden layer to the other. A fixed assignment (decoy always in group 0)
   would leak: single payloads are in group 0 half the time but decoys always,
   so a decoy found in group 0 would double the odds of a second layer.
7. **No marker.** The decoder reads the salt, runs Argon2id once, and tries
   group 0, group 1 and the full layout; the HMAC picks the right one. Each
   extra try is a read (a wrong layout's decrypted length field is almost
   always beyond the capacity and rejected at once), not another KDF call.
   Full-layout images from earlier builds keep decoding.
8. **Two layers only.** The code paths are general over the layer list, but
   the API (`EncodeLayers(decoy, hidden)`) and the CLI (`--decoy-input`) are
   fixed at two, and so is the split.

### What it costs

- **Grouped images need this build.** Builds from before this change only
  know the full layout. Default images are unchanged and decode with both.
- **Half the capacity in the grouped layout.** With `--deniable`, `encode`
  says so when a payload is too large for a group but fits the carrier.
- **The partition is public.** An analyst can run steganalysis per group: in a
  single-payload image one group is untouched, in a layered one both are
  modified. With the decoy password the analyst also knows which pixels the
  decoy wrote, so the rest of the decoy's group is untouched cover from the
  same image: a reference no cross-image detector has. Measured below, this
  makes the hidden layer easier to prove than a lone payload of its size.

## Measured: decoy only vs decoy + hidden

`stegbench -layers` asks the deniability question directly. Both classes go
through the real grouped encoder on 1 channel × 1 bit, BOSSbase 1.01 (all
10,000 images, 512×512, 5 splits). The negative class is a 40-byte decoy
alone (`steg.EncodeDeniable`). The positive class is the same decoy size plus a
hidden payload (`steg.EncodeLayers`). The detector is the whole-image SPAM +
FLD ensemble. For comparison, the simulated lone LSB-matching payload at the
hidden layer's rate, cover vs stego, on the same images:

| Hidden payload | Hidden rate (bpp) | P_E decoy vs decoy + hidden | P_E lone payload |
|---|---|---|---|
| 60 B | 0.0031 | 0.4629 ± 0.0029 | 0.4572 ± 0.0020 |
| 252 B | 0.0089 | 0.4031 ± 0.0021 | 0.3928 ± 0.0044 |
| 1020 B | 0.0323 | 0.2737 ± 0.0048 | 0.2680 ± 0.0051 |
| 4092 B | 0.1261 | 0.1397 ± 0.0037 | 0.1400 ± 0.0032 |
| whole group | 0.4998 | 0.0450 ± 0.0023 | 0.0447 ± 0.0020 |

Against this detector the threat model's bound holds with equality:
proving a hidden layer is as hard as detecting a lone payload of its size,
within about 0.01. It is slightly harder for small payloads, where the decoy's
changes add noise to both classes. The decoy neither covers for the hidden
layer nor betrays it. In practice, deniability is a size budget: a hidden
payload in the 64-byte block is near guessing, 256 bytes still mostly
(0.40), and from 1 KiB up the detector is right most of the time in a
512×512 single-channel carrier. Rate, not bytes, is what counts, so larger
carriers and more channels stretch the budget. Full table, RS rates and
caveats: README "Deniability".

## Measured: group-aware attackers

The detector above does not know the layout. Two that do
(`stegbench -layers -features group,decoy`, `cmd/stegbench/attack.go`):

- **`group`, no password.** Computes the partition from the plaintext salt.
  Features are masked residuals (`analysis.MaskedResiduals`): high-pass
  residuals of order one and two computed on the whole plane, histogrammed
  only at centre pixels of one group. Neighbours fall in either group at
  random, so the difference between the two groups' histograms isolates each
  centre's own ±1 change. Not knowing which group holds the decoy, it orders
  them by noisiness and uses f(noisier) − f(quieter) and f(quieter).
- **`decoy`, decoy password known** (the coercion case of the threat model).
  `steg.LayerFootprint` gives the decoy's group and exact pixels. Features:
  f(other group) − f(reference) and f(reference), where the reference is the
  decoy's group minus the decoy's pixels, untouched cover in both classes.

Same images, splits and ensemble as the table above (10,000 BOSSbase images,
40-byte decoy, 5 splits):

| Hidden payload | P_E `spam` | P_E `group` | P_E `decoy` | P_E lone payload |
|---|---|---|---|---|
| 60 B | 0.4626 ± 0.0018 | 0.4765 ± 0.0049 | 0.4060 ± 0.0048 | 0.4572 ± 0.0020 |
| 252 B | 0.4014 ± 0.0011 | 0.4289 ± 0.0029 | 0.2735 ± 0.0037 | 0.3928 ± 0.0044 |
| 1020 B | 0.2749 ± 0.0060 | 0.1523 ± 0.0025 | 0.1138 ± 0.0018 | 0.2680 ± 0.0051 |
| 4092 B | 0.1399 ± 0.0033 | 0.0399 ± 0.0011 | 0.0335 ± 0.0010 | 0.1400 ± 0.0032 |
| whole group | 0.0462 ± 0.0013 | 0.0109 ± 0.0013 | 0.0084 ± 0.0006 | 0.0447 ± 0.0020 |

The bound of the threat model, "no easier than detecting the hidden layer at
its own rate", does not hold against an adversary with the decoy password.
The rest of the decoy's group is an in-image reference, and with it the
hidden layer is easier to prove than a lone payload of the same size at every
size measured: 0.41 vs 0.46 at 60 bytes, 0.27 vs 0.39 at 252 bytes, 0.11 vs
0.27 at 1 KiB. Without the password, the partition alone already beats the
whole-image detector from 1 KiB up; for smaller layers the `group` attacker
often picks the wrong group as the reference and does worse than `spam`.

What this means for the size budget: under coercion, only a hidden payload in
the 64-byte block stays near guessing (right 59% of the time), and a kilobyte
or more in a 512×512 single-channel carrier should be assumed provable. These
attackers use 270 hand-picked residual features, not a rich model, so a
stronger adversary does better still. Larger carriers and more channels
lower the rate and stretch the budget, as before; by how much against this
attacker is not measured.

## Chaff and symmetric layer sizes

The group-aware attackers above win because the two groups of an image differ:
a decoy-only image leaves one group untouched, a two-layer image does not.
The encoder now removes that difference. Both groups of every grouped image
carry streams of the same length:

- **One payload.** The other group gets *chaff*: a block of random bytes of
  the payload's block length, written by the same stream writer (same LSB
  matching, same stream start) under an order key and cipher keys taken from
  `crypto/rand`. No password derives those keys, so chaff never decodes, and
  since a real layer is ciphertext it is statistically the same thing.
- **Decoy + hidden.** The hidden block is padded with random bytes to the
  decoy's block length. The padding is inside the encrypted block, so decoding
  is unchanged.
- **The decoy is never padded beyond its own bucket.** Whoever holds the decoy
  password sees its real length; a 40-byte decoy inside a 1024-byte block
  would be proof of a hidden layer of that bucket, because a single-payload
  encode never produces it. Hence the rule: the decoy's bucket must be at
  least the hidden payload's (sender tag included), or the encode is rejected
  (`CheckLayers`; the CLI checks before prompting and names the smallest decoy
  that would do).

No format change: decoders are untouched. The full layout writes no chaff.

### Measured

BOSSbase 1.01, 3,000 images (seed 1), 512×512, 1 channel × 1 bit, 5 splits,
decoy of the same size as the hidden payload (`-decoy match`), the same grid
before (commit without chaff) and after. P_E, decoy only vs decoy + hidden:

| hidden | spam before | spam after | group before | group after | decoy before | decoy after |
|---|---|---|---|---|---|---|
| 60 B | 0.468 | 0.500 | 0.490 | 0.507 | 0.413 | 0.496 |
| 252 B | 0.418 | 0.497 | 0.348 | 0.498 | 0.282 | 0.497 |
| 1020 B | 0.320 | 0.496 | 0.147 | 0.502 | 0.118 | 0.503 |
| 4092 B | 0.169 | 0.502 | 0.040 | 0.495 | 0.039 | 0.504 |
| whole group | 0.039 | 0.496 | 0.014 | 0.497 | 0.082 | 0.505 |

    stegbench -dir BOSSbase_1.01 -n 3000 -workers 16 -layers -features spam,group,decoy -hidden 60,252,1020,4092,max

(Measured with hidden sizes 60, 252, 1020 and 4092 bytes, the largest
payloads of the 64-, 256-, 1024- and 4096-byte blocks at the time. Since
every block keeps room for a sender tag (ADR-003, 2026-12-04), the same
blocks hold 44, 236, 1004 and 4076 bytes, the current `-hidden` default.)

With chaff every attacker is at guessing for every size (std over splits up
to 0.013): the two classes write the same amount of statistically identical
data in both groups, so there is nothing left to compare.

The cost is on the other axis, cover vs stego for a single payload
(`-methods tool,grouped -rates 0.01,0.05,0.1,0.2,0.4`, same images; `tool` is
the full layout, unchanged):

| rate (bpp) | grouped before | grouped after | full |
|---|---|---|---|
| 0.01 | 0.392 | 0.337 | 0.392 |
| 0.05 | 0.213 | 0.147 | 0.211 |
| 0.1 | 0.150 | 0.096 | 0.148 |
| 0.2 | 0.094 | 0.049 | 0.096 |
| 0.4 | 0.048 | 0.020 | 0.049 |

The rates are the requested ones. The encoder writes whole padding buckets,
so each row is the block whose rate is closest: 256, 2,048, 4,096, 8,192 and
16,384 bytes in the full layout, which writes 0.009, 0.064, 0.127, 0.252 and
0.502 bpp. The grouped columns use the same blocks (the whole group in the
last row), so the comparison within a row is like for like.

A grouped payload now changes twice the pixels and is detected like a lone
payload of twice the rate: deniability costs a factor of 2 in embedding rate.
The full layout does not pay it and offers no deniability, which is why
grouped is opt-in (design decision 5).

### Measured: three channels and the parallel encoder

The grid above is 1 channel and the sequential encoder. The same run with
`-layer-channels 3` and/or `-parallel` (`steg.EncodeDeniableParallel` and
`steg.EncodeLayersParallel`), the same 3,000 images, plus the 1-channel
sequential run repeated as a control. P_E, decoy only vs decoy + hidden, range
over the five hidden sizes (60, 252, 1020, 4092 bytes, whole group):

| configuration | `spam` | `group` | `decoy` |
|---|---|---|---|
| 1 ch, sequential (control) | 0.502 – 0.504 | 0.496 – 0.509 | 0.495 – 0.502 |
| 1 ch, parallel | 0.493 – 0.499 | 0.489 – 0.506 | 0.497 – 0.500 |
| 3 ch, sequential | 0.496 – 0.502 | 0.497 – 0.507 | 0.497 – 0.512 |
| 3 ch, parallel | 0.496 – 0.502 | 0.493 – 0.510 | 0.485 – 0.501 |

    stegbench -dir BOSSbase_1.01 -n 3000 -workers 16 -layers -features spam,group,decoy -hidden 60,252,1020,4092,max [-layer-channels 3] [-parallel]

(Same blocks as above; today `-hidden 44,236,1004,4076,max`.)

All 60 cells are within the control's own spread of guessing (std over
splits up to 0.013). The two farthest, 0.512 and 0.485, are the same attacker
and size (`decoy`, 4092 B) in the two 3-channel runs, on opposite sides of
0.5, and neither grows with the payload. At 3 channels the whole-group row
changes half the R plane and is still at 0.50. The parallel workers' chunked
write order leaves nothing these detectors see.

How it was measured: BOSSbase is grayscale, so the cover plane is copied to
R, G and B and the attackers' residuals come from R; at 3 channels R carries
a third of each stream's bits (the `chg` column drops to a third). `group`
and `decoy` read the salt and the decoy layer from the whole RGB image, since
at 3 channels both span R, G and B. Not measured: an attacker that compares
channels, which needs a colour corpus (see Open questions).

The tables of the two sections above were measured before chaff, with a
40-byte decoy, a combination the encoder now rejects for larger hidden
payloads; they are kept as the record of why chaff exists.

## Open questions

- **Decoy size as a signal.** The hidden payload is bounded by the decoy's
  bucket, so users will pick large decoys for large secrets. A decoy much
  larger than its content plausibly needs is circumstantial, not statistical,
  evidence; not addressed.
- **Stronger features.** Richer residual sets (SRM-style) against chaff vs a
  real layer. In principle there is nothing to find (both are uniformly
  random bits through the same writer), but only the three attackers above
  were measured.
- **Colour.** All measurements are on grayscale covers, with the attackers
  on one plane. A colour corpus, and an attacker that uses the correlation
  between R, G and B, would test 3-channel deniability properly. Chaff fills
  the other group in the decoy-only class too, so a channel comparison should
  see both classes alike, but that is an argument, not a measurement.
- **More layers.** More than two groups would cut each group's capacity
  further and widen the group-aware signal; not planned.
