#!/usr/bin/env python3
"""Makes cli/internal/lanscan/makers.bin, the maker of a device by its MAC address, from the IEEE's public lists.

Usage: cli/tools/mkmakers.py <directory with oui.csv, mam.csv and oui36.csv>

The lists: https://standards-oui.ieee.org/oui/oui.csv, /oui28/mam.csv and /oui36/oui36.csv.
The file is raw deflate over one record per maker: its name (length, UTF-8), then for prefixes of 24, 28 and 36 bits how
many there are and each one's distance from the one before. Numbers are unsigned varints (Go's encoding/binary).
"""
import csv
import re
import sys
import zlib
from pathlib import Path

OUT = Path(__file__).resolve().parent.parent / "internal/lanscan/makers.bin"
MAX_NAME = 32

# Makers people know under a shorter name than the one registered: the start of the registered name, lower case.
BRANDS = [
    ("hewlett packard enterprise", "HPE"), ("hewlett packard", "HP"), ("hewlett-packard", "HP"), ("hp", "HP"),
    ("tp-link", "TP-Link"), ("tp link", "TP-Link"), ("d-link", "D-Link"), ("asustek", "ASUS"), ("lg electronics", "LG"), ("lg innotek", "LG"),
    ("samsung", "Samsung"), ("huawei", "Huawei"), ("xiaomi", "Xiaomi"), ("beijing xiaomi", "Xiaomi"), ("guangdong oppo", "OPPO"),
    ("vivo mobile", "vivo"), ("realme", "realme"), ("oneplus", "OnePlus"), ("honor device", "Honor"), ("zte", "ZTE"), ("motorola mobility", "Motorola"),
    ("sony", "Sony"), ("google", "Google"), ("amazon", "Amazon"), ("microsoft", "Microsoft"), ("intel", "Intel"), ("cisco", "Cisco"),
    ("avm", "AVM"), ("raspberry pi", "Raspberry Pi"), ("espressif", "Espressif"), ("eero", "eero"), ("ubiquiti", "Ubiquiti"),
    ("hangzhou hikvision", "Hikvision"), ("zhejiang dahua", "Dahua"), ("seiko epson", "Epson"), ("canon", "Canon"), ("brother", "Brother"),
    ("philips lighting", "Philips Hue"), ("signify", "Philips Hue"), ("routerboard", "MikroTik"), ("mikrotik", "MikroTik"), ("synology", "Synology"),
    ("qnap", "QNAP"), ("netgear", "NETGEAR"), ("nintendo", "Nintendo"), ("sonos", "Sonos"), ("roku", "Roku"), ("tuya", "Tuya"),
    ("dell", "Dell"), ("lenovo", "Lenovo"), ("micro-star", "MSI"), ("giga-byte", "GIGABYTE"), ("hon hai", "Foxconn"), ("hmd global", "Nokia"),
    ("nokia", "Nokia"), ("new h3c", "H3C"), ("hangzhou h3c", "H3C"), ("tecno mobile", "TECNO"), ("itel mobile", "itel"), ("infinix", "Infinix"),
    ("htc", "HTC"), ("tcl", "TCL"), ("tct mobile", "TCL"), ("ibm", "IBM"), ("shenzhen skyworth", "Skyworth"), ("gd midea", "Midea"),
    ("belkin", "Belkin"), ("tenda", "Tenda"), ("shenzhen mercury", "Mercury"), ("3com", "3Com"), ("arris", "ARRIS"), ("sagemcom", "Sagemcom"),
]
LEGAL = re.compile(
    r"[\s,.(]+(incorporated|inc|corporation|corporate|corp|company|co|limited|ltd|llc|l\.l\.c|gmbh|ag|kg|sa|s\.a|srl|s\.r\.l|s\.p\.a|spa|bv|b\.v|nv|ab|oy|a/s|as|aps|"
    r"plc|pte|pty|pvt|private|sdn|bhd|kft|sas|s\.a\.s|sl|s\.l|lp|co\.,?\s*ltd|technology|technologies|electronics|electronic|communication|"
    r"communications|telecommunication|telecommunications|international|intl|mfg|usa)[\s.,)]*$", re.I)


def brand(name: str) -> str:
    name = " ".join("".join(c if c.isprintable() else " " for c in name.replace("，", ",")).split())
    low = name.lower()
    if low in ("", "private", "ieee registration authority"):
        return ""
    for start, short in BRANDS:
        if low.startswith(start) and not low[len(start):len(start) + 1].isalpha():
            return short
    while (short := LEGAL.sub("", name)) != name and short:
        name = short
    name = name.strip(" ,.&-(")
    if name.isupper() and len(name) > 5:
        name = " ".join(w.capitalize() if len(w) > 3 else w for w in name.split())
    if len(name) > MAX_NAME:
        name = name[:MAX_NAME + 1].rsplit(" ", 1)[0][:MAX_NAME].strip(" ,.&-(")
    return name


def varint(n: int) -> bytes:
    out = bytearray()
    while n >= 0x80:
        out.append(n & 0x7F | 0x80)
        n >>= 7
    out.append(n)
    return bytes(out)


def main() -> None:
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    makers: dict[str, list[set[int]]] = {}
    for index, (file, digits, least) in enumerate((("oui.csv", 6, 30000), ("mam.csv", 7, 5000), ("oui36.csv", 9, 5000))):
        with open(Path(sys.argv[1]) / file, encoding="utf-8", newline="") as source:
            rows = list(csv.DictReader(source))
        if len(rows) < least:
            sys.exit(f"{file} has {len(rows)} rows: not the whole list")
        for row in rows:
            prefix, name = row["Assignment"], brand(row["Organization Name"])
            if len(prefix) != digits:
                sys.exit(f"{file}: {prefix!r} is not {digits} digits")
            if name:
                makers.setdefault(name, [set(), set(), set()])[index].add(int(prefix, 16))
    raw = bytearray()
    for name in sorted(makers):
        raw += varint(len(name.encode())) + name.encode()
        for prefixes in makers[name]:
            raw += varint(len(prefixes))
            last = 0
            for prefix in sorted(prefixes):
                raw += varint(prefix - last)
                last = prefix
    packer = zlib.compressobj(9, zlib.DEFLATED, -15, 9)
    packed = packer.compress(bytes(raw)) + packer.flush()
    OUT.write_bytes(packed)
    print(f"{len(makers)} makers, {sum(len(p) for m in makers.values() for p in m)} prefixes, {len(raw)} bytes, {len(packed)} packed")


if __name__ == "__main__":
    main()
