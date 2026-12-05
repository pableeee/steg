#!/usr/bin/env python3
"""Cross-check jpegdct against libjpeg via python jpeglib (1.0.x).

Usage: crosscheck.py JPEG DUMP

DUMP is written by jpegdct's TestCrossCheckJpeglib: little-endian int32
ncomp, then per component int32 blocksH, blocksW, the blocks as int32
(raster order, 64 natural-order coefficients each) and the quantization
table as 64 int32 (natural order). Exits 0 when jpeglib reads the same
coefficients and tables from JPEG and PIL can decode it; prints a summary.
"""
import sys
import numpy as np
import jpeglib
from PIL import Image

path, dump = sys.argv[1], sys.argv[2]
raw = np.fromfile(dump, dtype="<i4")
pos = 0
def take(n):
    global pos
    out = raw[pos:pos + n]
    pos += n
    return out

ncomp = int(take(1)[0])
ours = []
for _ in range(ncomp):
    bh, bw = (int(x) for x in take(2))
    blocks = take(bh * bw * 64).reshape(bh, bw, 8, 8)
    qt = take(64).reshape(8, 8)
    ours.append((blocks, qt))

d = jpeglib.read_dct(path)
theirs = [d.Y] + ([d.Cb, d.Cr] if d.Cb is not None else [])
qidx = list(d.quant_tbl_no) if d.quant_tbl_no is not None else [0] * ncomp
if len(theirs) != ncomp:
    sys.exit(f"FAIL {path}: {ncomp} components, jpeglib {len(theirs)}")
bad = 0
total = 0
for i, ((blocks, qt), arr) in enumerate(zip(ours, theirs)):
    if blocks.shape != arr.shape:
        sys.exit(f"FAIL {path}: component {i} shape {blocks.shape} vs jpeglib {arr.shape}")
    diff = int(np.count_nonzero(blocks != arr.astype(np.int32)))
    bad += diff
    total += blocks.size
    if not np.array_equal(qt, d.qt[qidx[i]].astype(np.int32)):
        sys.exit(f"FAIL {path}: component {i} quantization table differs")
Image.open(path).load()
if bad:
    sys.exit(f"FAIL {path}: {bad} of {total} coefficients differ")
print(f"OK {path}: {ncomp} components, {total} coefficients identical, tables identical, PIL decodes")
