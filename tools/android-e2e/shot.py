#!/usr/bin/env python3
"""Reads emulator screenshots (Maestro's and adb's: 8-bit non-interlaced PNGs), standard library only.

  shot.py dominant IN.png X0 Y0 X1 Y1     the most common colour of the region (fractions of the width and height)
  shot.py crop IN.png OUT.png X0 Y0 X1 Y1 [ZOOM]   the region as its own PNG, enlarged ZOOM times (default 1)
  shot.py keys UIDUMP.xml     the region (fractions) around the extra keys "Slash" and "Dash", from `uiautomator dump`
"""
import re
import xml.etree.ElementTree as ET
import collections
import struct
import sys
import zlib


def decode(path):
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
    rows = []
    for y in range(h):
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
        rows.append(b"".join(bytes(line[x * bpp:x * bpp + 3]) for x in range(w)))
        prev = line
    return w, h, rows


def region(w, h, fr):
    x0, y0, x1, y1 = fr
    return int(w * x0), int(h * y0), max(int(w * x1), int(w * x0) + 1), max(int(h * y1), int(h * y0) + 1)


def dominant(path, fr):
    w, h, rows = decode(path)
    x0, y0, x1, y1 = region(w, h, fr)
    counts = collections.Counter()
    for y in range(y0, y1):
        row = rows[y]
        for x in range(x0, x1):
            counts[row[x * 3:x * 3 + 3]] += 1
    colour, n = counts.most_common(1)[0]
    print("#" + colour.hex() + " %.0f%%" % (100 * n / sum(counts.values())))


def png(path, w, h, rows):
    def chunk(kind, body):
        return struct.pack(">I", len(body)) + kind + body + struct.pack(">I", zlib.crc32(kind + body) & 0xFFFFFFFF)
    raw = b"".join(b"\x00" + r for r in rows)
    open(path, "wb").write(b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0))
                           + chunk(b"IDAT", zlib.compress(raw, 6)) + chunk(b"IEND", b""))


def crop(src, dst, fr, zoom):
    w, h, rows = decode(src)
    x0, y0, x1, y1 = region(w, h, fr)
    out = []
    for y in range(y0, y1):
        line = rows[y][x0 * 3:x1 * 3]
        big = b"".join(line[i:i + 3] * zoom for i in range(0, len(line), 3))
        out.extend([big] * zoom)
    png(dst, (x1 - x0) * zoom, (y1 - y0) * zoom, out)
    print("%s: %dx%d" % (dst, (x1 - x0) * zoom, (y1 - y0) * zoom))


def keys(path):
    boxes, screen = {}, None
    for node in ET.parse(path).iter("node"):
        b = [int(v) for v in re.findall(r"\d+", node.get("bounds", ""))]
        if len(b) != 4:
            continue
        screen = screen or b
        if node.get("content-desc") in ("Slash", "Dash"):
            boxes[node.get("content-desc")] = b
    if len(boxes) != 2:
        sys.exit("no Slash and Dash keys in the screen dump: " + path)
    x0 = min(b[0] for b in boxes.values()); x1 = max(b[2] for b in boxes.values())
    y0 = min(b[1] for b in boxes.values()); y1 = max(b[3] for b in boxes.values())
    pad = x1 - x0
    print("%.4f %.4f %.4f %.4f" % (max(0, x0 - pad) / screen[2], y0 / screen[3] - 0.01, min(screen[2], x1 + pad) / screen[2], y1 / screen[3] + 0.01))


if __name__ == "__main__":
    cmd, args = sys.argv[1], sys.argv[2:]
    if cmd == "dominant":
        dominant(args[0], [float(v) for v in args[1:5]])
    elif cmd == "crop":
        crop(args[0], args[1], [float(v) for v in args[2:6]], int(args[6]) if len(args) > 6 else 1)
    elif cmd == "keys":
        keys(args[0])
    else:
        sys.exit(__doc__)
