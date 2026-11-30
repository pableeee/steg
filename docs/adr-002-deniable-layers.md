# ADR-002: Deniable layers

Status: accepted and implemented. Grouped layout (disjoint pixel groups, fixed
50-50 split) is the default for every encode; `--full` keeps the whole-carrier
layout; exactly two layers (decoy and hidden).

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
the hidden layer's embedding rate, which `stegbench` already measures (P_E ≈
0.45 for a 64-byte block in a 512×512 single-channel carrier, lower for larger
payloads). Deniability is never better than the hidden layer's
undetectability.

Three things must not leak on top of that:

- Format: each layer must be byte-for-byte a valid stream for its password,
  with no flag, count or version that differs between one-layer and two-layer
  images.
- Layout: the layout a decoy is found in must be the layout any image is found
  in. If only layered images used the grouped layout, a decoy found in a group
  would itself be the evidence: "you used decoy mode, give me the other
  password". This is why the grouped layout is the default for single payloads
  too, and why a VeraCrypt outer volume always has room for a hidden one.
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
5. **Grouped is the default for every encode**, including a single payload,
   for the layout argument in the threat model. `--full` keeps the whole-carrier
   layout for payloads that need the capacity; such images offer no
   deniability, which is honest: a payload that fills the carrier leaves no
   room for another.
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

- **Format break.** Default images do not decode with builds from before this
  change, which only know the full layout. `--full` writes images they read.
- **Half the capacity by default.** `encode` suggests `--full` when a payload
  is too large for a group but fits the carrier.
- **The partition is public.** An analyst can run steganalysis per group: in a
  single-payload image one group is untouched, in a layered one both are
  modified. Telling them apart is detecting the hidden layer at its own rate,
  the bound stated above, but the analyst knows where to look and can use the
  clean group of single-payload images as a reference.

## Open questions

- **Class-wise steganalysis.** `stegbench` should measure the case above:
  train on per-group features of single-payload vs decoy-plus-hidden images at
  equal decoy size, across hidden sizes. That gives the hidden-layer size up to
  which deniability holds in practice.
- **Embedding-rate consistency.** Whether the decoy should be padded to a
  larger bucket so that the total change count is consistent with the decoy
  alone. An adversary who estimates the embedding rate of the decoy's group
  only sees the decoy; the other group's rate is the class-wise question above,
  so this may be moot. Measure before adding it.
- **More layers.** More than two groups would cut each group's capacity
  further and widen the class-wise signal; not planned.
