#!/usr/bin/env python3
"""The drawer's status-bar strip: the same colour whether the list is at its top or scrolled.

Usage: drawer-band.py TOP.png SCROLLED.png [BACK.png]
The strip is the top 100 px of the drawer's left 60% (the drawer is about 74% of a phone's width). A scrolled list whose
selected pill is painted over the status bar changes the strip's colours: the drawer surface must fill at least 90% of it.
Pure standard library: Maestro's screenshots are 8-bit non-interlaced PNGs.
"""
import collections
import struct
import sys
import zlib

BAND, SHARE = 100, 0.6


def band(path):
    data = open(path, "rb").read()
    assert data[:8] == b"\x89PNG\r\n\x1a\n", "not a PNG: " + path
    pos, idat = 8, b""
    while pos < len(data):
        n, kind = struct.unpack(">I4s", data[pos:pos + 8])
        body = data[pos + 8:pos + 8 + n]
        pos += 12 + n
        if kind == b"IHDR":
            w, h, depth, ctype, _, _, interlace = struct.unpack(">IIBBBBB", body)
        elif kind == b"IDAT":
            idat += body
    assert depth == 8 and interlace == 0 and ctype in (2, 6), "unsupported PNG"
    bpp = 3 if ctype == 2 else 4
    stride = w * bpp
    raw = zlib.decompress(idat)
    prev = bytearray(stride)
    counts = collections.Counter()
    for y in range(min(BAND, h)):
        f = raw[y * (stride + 1)]
        line = bytearray(raw[y * (stride + 1) + 1:(y + 1) * (stride + 1)])
        for i in range(stride):
            a = line[i - bpp] if i >= bpp else 0
            b = prev[i]
            c = prev[i - bpp] if i >= bpp else 0
            if f == 1:
                line[i] = (line[i] + a) & 255
            elif f == 2:
                line[i] = (line[i] + b) & 255
            elif f == 3:
                line[i] = (line[i] + ((a + b) >> 1)) & 255
            elif f == 4:
                p = a + b - c
                pa, pb, pc = abs(p - a), abs(p - b), abs(p - c)
                line[i] = (line[i] + (a if pa <= pb and pa <= pc else b if pb <= pc else c)) & 255
        for x in range(int(w * SHARE)):
            counts[bytes(line[x * bpp:x * bpp + 3])] += 1
        prev = line
    colour, n = counts.most_common(1)[0]
    return colour, n / sum(counts.values())


def hexc(c):
    return "#" + c.hex()


shots = sys.argv[1:]
found = [band(p) for p in shots]
print("status-bar strip colour: " + ", ".join(f"{p.rsplit('/', 1)[-1]} {hexc(c)} ({share:.0%})" for p, (c, share) in zip(shots, found)))
# One colour in every shot, and that colour fills (nearly) the whole strip: the clock and icons are the rest.
sys.exit(0 if len({c for c, _ in found}) == 1 and all(share >= 0.9 for _, share in found) else 1)
