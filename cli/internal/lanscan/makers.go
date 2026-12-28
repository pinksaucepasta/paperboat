package lanscan

import (
	"bufio"
	"bytes"
	"compress/flate"
	_ "embed"
	"encoding/binary"
	"io"
	"net"
)

// makersPacked is the IEEE's lists of who makes which network cards, made by cli/tools/mkmakers.py. It is read through
// once for the MACs of a scan nobody looked up yet, and never held unpacked.
//
//go:embed makers.bin
var makersPacked []byte

// makersOf returns the makers of macs, by their text. A MAC a device made up has none.
func makersOf(macs []net.HardwareAddr) map[string]string {
	type block struct {
		prefix uint64
		size   int // 0: 24 bits, 1: 28, 2: 36
	}
	wanted, sizes := map[block][]string{}, map[string]int{}
	for _, mac := range macs {
		if len(mac) != 6 || mac[0]&3 != 0 {
			continue
		}
		whole := binary.BigEndian.Uint64(append([]byte{0, 0}, mac...))
		for size, bits := range []int{24, 28, 36} {
			key := block{whole >> (48 - bits), size}
			wanted[key] = append(wanted[key], mac.String())
		}
	}
	out := map[string]string{}
	if len(wanted) == 0 {
		return out
	}
	in := bufio.NewReader(flate.NewReader(bytes.NewReader(makersPacked)))
	for {
		length, err := binary.ReadUvarint(in)
		if err != nil {
			return out // the end
		}
		name := make([]byte, min(length, 255))
		if _, err := io.ReadFull(in, name); err != nil {
			return out
		}
		for size := range 3 {
			count, _ := binary.ReadUvarint(in)
			prefix := uint64(0)
			for range count {
				step, err := binary.ReadUvarint(in)
				if err != nil {
					return out
				}
				prefix += step
				for _, mac := range wanted[block{prefix, size}] {
					if have, ok := sizes[mac]; !ok || size >= have { // the smaller block is the more exact one
						out[mac], sizes[mac] = string(name), size
					}
				}
			}
		}
	}
}
