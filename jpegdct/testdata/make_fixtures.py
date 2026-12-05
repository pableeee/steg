#!/usr/bin/env python3
"""Regenerate the progressive fixtures and their libjpeg golden coefficients.

Run from this directory: python3 make_fixtures.py
Needs Pillow (libjpeg) and jpeglib 1.0.x. Each NAME.jpg is a synthetic image
saved by Pillow; NAME.coef is what jpeglib (libjpeg) reads from it, in the
dump format of crosscheck.py. TestGoldenFixtures compares Decode with them,
so `go test` covers progressive files and restart intervals without Python.
"""
import numpy as np
import jpeglib
from PIL import Image

FIXTURES = [
    # name, width, height, mode, subsampling, restart blocks
    ("prog_420_rst", 37, 21, "RGB", 2, 3),
    ("prog_422_rst", 61, 19, "RGB", 1, 2),
    ("prog_444", 23, 17, "RGB", 0, 0),
    ("prog_gray_rst", 29, 13, "L", 0, 1),
]

def pixels(w, h, mode, seed):
    rng = np.random.default_rng(seed)
    y, x = np.mgrid[0:h, 0:w]
    a = np.stack([x * 255 // max(w - 1, 1), y * 255 // max(h - 1, 1),
                  rng.integers(0, 256, (h, w))], -1).astype(np.uint8)
    im = Image.fromarray(a, "RGB")
    return im.convert("L") if mode == "L" else im

for i, (name, w, h, mode, sub, rst) in enumerate(FIXTURES):
    kw = dict(quality=75, subsampling=sub, progressive=True, optimize=True)
    if rst:
        kw["restart_marker_blocks"] = rst
    pixels(w, h, mode, i).save(name + ".jpg", **kw)
    d = jpeglib.read_dct(name + ".jpg")
    comps = [d.Y] + ([d.Cb, d.Cr] if d.Cb is not None else [])
    out = [np.array([len(comps)], "<i4")]
    for c, arr in enumerate(comps):
        out.append(np.array(arr.shape[:2], "<i4"))
        out.append(arr.astype("<i4").ravel())
        out.append(d.qt[d.quant_tbl_no[c]].astype("<i4").ravel())
    np.concatenate(out).tofile(name + ".coef")
    print(name, [a.shape for a in comps])
