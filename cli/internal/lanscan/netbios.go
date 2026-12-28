package lanscan

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	netbiosPort = 137
	netbiosWait = time.Second
)

// queryNetBIOS asks each target for its NetBIOS names (node status, RFC 1002 section 4.2.17): what Windows PCs, NAS and
// older printers are called.
func queryNetBIOS(ctx context.Context, targets []netip.Addr) map[netip.Addr]string {
	return netbiosOn(ctx, targets, netbiosPort)
}

func netbiosOn(ctx context.Context, targets []netip.Addr, port uint16) map[netip.Addr]string {
	names := map[netip.Addr]string{}
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return names
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Now()) })
	defer stop()
	id := randomID()
	waiting := make(map[netip.Addr]bool, len(targets))
	for _, target := range targets {
		waiting[target] = true
	}
	go func() {
		defer safego.Report()
		packet := netbiosQuery(id)
		ticker := time.NewTicker(warmInterval / 4)
		defer ticker.Stop()
		for _, target := range targets {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			_, _ = conn.WriteToUDPAddrPort(packet, netip.AddrPortFrom(target, port)) // unreachable hosts fail; expected
		}
		if ctx.Err() == nil {
			_ = conn.SetReadDeadline(time.Now().Add(netbiosWait))
		}
	}()
	buffer := make([]byte, 1500)
	for range 4 * MaxItems {
		n, source, err := conn.ReadFromUDPAddrPort(buffer)
		if err != nil && ctx.Err() == nil && !isTimeout(err) {
			continue // Windows reports a port that is closed here
		}
		if err != nil {
			break
		}
		ip := source.Addr().Unmap()
		if !waiting[ip] || source.Port() != port {
			continue
		}
		if name := netbiosName(buffer[:n], id); name != "" {
			names[ip] = name
		}
		delete(waiting, ip)
		if len(waiting) == 0 {
			break
		}
	}
	return names
}

func isTimeout(err error) bool {
	failure, ok := err.(net.Error)
	return ok && failure.Timeout()
}

// netbiosQuery asks for the names of whoever gets it: the question is "*", in the encoding of RFC 1001 section 14.1.
func netbiosQuery(id uint16) []byte {
	packet := binary.BigEndian.AppendUint16(nil, id)
	packet = append(packet, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 32)
	packet = append(packet, "CK"+strings.Repeat("A", 30)...)
	return append(packet, 0, 0, 0x21, 0, 1)
}

// netbiosName is the computer's name in a node status answer: its first unique name of suffix 0 (workstation), else
// 0x20 (file server); "" when the packet is no such answer.
func netbiosName(packet []byte, id uint16) string {
	const header, name, row = 12, 34, 18
	names := header + name + 10
	if len(packet) <= names || binary.BigEndian.Uint16(packet) != id || packet[2]&0xf8 != 0x80 || packet[3]&0xf != 0 ||
		binary.BigEndian.Uint16(packet[6:]) == 0 || packet[header] != 32 || binary.BigEndian.Uint16(packet[header+name:]) != 0x21 {
		return ""
	}
	server := ""
	for index := range int(packet[names]) {
		start := names + 1 + index*row
		if start+row > len(packet) {
			break
		}
		entry := packet[start : start+row]
		text := strings.TrimRight(string(entry[:15]), " \x00")
		if entry[16]&0x80 != 0 || text == "" || strings.ContainsFunc(text, func(r rune) bool { return r < ' ' || r > '~' }) {
			continue // a group's name, or one in the computer's own code page
		}
		switch entry[15] {
		case 0:
			return text
		case 0x20:
			server = text
		}
	}
	return server
}
