// Package lanscan runs on-demand discovery of the hosts on a machine's LAN for Services: the OS neighbour (ARP/NDP)
// table plus one-shot mDNS answers as name hints, and an opt-in ARP warm of the machine's own private subnets. It
// never sweeps ports. It also sends Wake-on-LAN magic packets.
package lanscan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
)

const (
	MaxItems      = 1024             // neighbours in one result (POST /v1/runtime-discoveries)
	MaxNames      = 8                // name hints per neighbour
	maxNameLength = 253              // bytes per name hint
	MaxDuration   = 20 * time.Second // one whole scan
	MaxReport     = 240 << 10        // JSON bytes of the items, under the server's 256 KiB body limit
	warmBudget    = 5 * time.Second  // of MaxDuration; a slow warm still leaves time to read the table
	mdnsWait      = 3 * time.Second  // how long mDNS answers are collected
	warmSettle    = time.Second      // after a warm, for ARP replies to land in the table
	warmInterval  = 2 * time.Millisecond
)

// MDNSService is one service a neighbour announced over mDNS.
type MDNSService struct {
	Type string `json:"type"` // "_ssh._tcp"
	Port int    `json:"port"`
}

// Neighbor is one host seen on the LAN (the server's Neighbor without published_service_id).
type Neighbor struct {
	IP           string        `json:"ip"`
	MAC          string        `json:"mac,omitempty"`
	Names        []string      `json:"names"`
	Sources      []string      `json:"sources"`
	MDNSServices []MDNSService `json:"mdns_services"`
	LastSeen     time.Time     `json:"last_seen"`
}

// neighbor is one row of the OS neighbour table.
type neighbor struct {
	ip  netip.Addr
	mac net.HardwareAddr
}

// Scan reads the neighbour table and mDNS answers (after an ARP warm when warm is set), bounded by MaxDuration and
// MaxItems. It fails only when neither source answered.
func Scan(ctx context.Context, warm bool) ([]Neighbor, error) {
	ctx, cancel := context.WithTimeout(ctx, MaxDuration)
	defer cancel()
	own, err := InterfacePrefixes()
	if err != nil {
		return nil, err
	}
	if warm {
		warmCtx, stop := context.WithTimeout(ctx, warmBudget)
		err := warmARP(warmCtx, warmTargets(own))
		stop()
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(warmSettle):
		}
	}
	hints, mdnsErr := queryMDNS(ctx, mdnsWait)
	table, tableErr := readNeighbors()
	if mdnsErr != nil && tableErr != nil {
		return nil, fmt.Errorf("read the neighbour table: %w; query mDNS: %w", tableErr, mdnsErr)
	}
	return merge(table, hints, own, time.Now().UTC()), nil
}

// merge joins table rows and mDNS hints by IP, drops what Services can never publish (this machine, loopback,
// link-local, multicast, broadcast, metadata) and bounds the result. An mDNS answer only names hosts on this
// machine's own subnets: a spoofed record cannot add a far address. The result stays within MaxItems and
// MaxReport bytes.
func merge(table []neighbor, hints map[netip.Addr]*mdnsHint, own []netip.Prefix, now time.Time) []Neighbor {
	byIP := map[netip.Addr]*Neighbor{}
	get := func(ip netip.Addr) *Neighbor {
		ip = ip.Unmap()
		if nativeprivate.RefusedLANAddress(ip) || ownAddress(ip, own) {
			return nil
		}
		if n := byIP[ip]; n != nil {
			return n
		}
		if len(byIP) >= MaxItems {
			return nil
		}
		n := &Neighbor{IP: ip.String(), Names: []string{}, Sources: []string{}, MDNSServices: []MDNSService{}, LastSeen: now}
		byIP[ip] = n
		return n
	}
	for _, row := range table {
		if n := get(row.ip); n != nil {
			n.MAC = row.mac.String()
			if !slices.Contains(n.Sources, "arp") {
				n.Sources = append(n.Sources, "arp")
			}
		}
	}
	for ip, hint := range hints {
		if !onOwnSubnet(ip.Unmap(), own) {
			continue
		}
		n := get(ip)
		if n == nil {
			continue
		}
		n.Sources = append(n.Sources, "mdns")
		for _, name := range hint.names {
			if len(n.Names) < MaxNames && len(name) <= maxNameLength && !slices.Contains(n.Names, name) {
				n.Names = append(n.Names, name)
			}
		}
		n.MDNSServices = append(n.MDNSServices, hint.services...)
	}
	out := make([]Neighbor, 0, len(byIP))
	for _, n := range byIP {
		out = append(out, *n)
	}
	slices.SortFunc(out, func(a, b Neighbor) int {
		return netip.MustParseAddr(a.IP).Compare(netip.MustParseAddr(b.IP))
	})
	size := 0
	for index, n := range out {
		encoded, _ := json.Marshal(n)
		if size += len(encoded) + 1; size > MaxReport {
			return out[:index]
		}
	}
	return out
}

func onOwnSubnet(ip netip.Addr, own []netip.Prefix) bool {
	return slices.ContainsFunc(own, func(prefix netip.Prefix) bool { return prefix.Bits() > 0 && prefix.Masked().Contains(ip) })
}

func ownAddress(ip netip.Addr, own []netip.Prefix) bool {
	for _, prefix := range own {
		if prefix.Addr() == ip || ip.Is4() && prefix.Addr().Is4() && prefix.Bits() <= 30 && Broadcast(prefix) == ip {
			return true
		}
	}
	return false
}

// InterfacePrefixes returns this machine's interface addresses with their subnets.
func InterfacePrefixes() ([]netip.Prefix, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("read this machine's interface addresses: %w", err)
	}
	var prefixes []netip.Prefix
	for _, addr := range addrs {
		if network, ok := addr.(*net.IPNet); ok {
			ip, ok := netip.AddrFromSlice(network.IP)
			bits, _ := network.Mask.Size()
			if ok {
				prefixes = append(prefixes, netip.PrefixFrom(ip.Unmap(), bits))
			}
		}
	}
	return prefixes, nil
}

// Broadcast is the highest address of an IPv4 prefix (its directed broadcast).
func Broadcast(prefix netip.Prefix) netip.Addr {
	raw := prefix.Masked().Addr().As4()
	host := uint32(1)<<(32-prefix.Bits()) - 1
	value := uint32(raw[0])<<24 | uint32(raw[1])<<16 | uint32(raw[2])<<8 | uint32(raw[3]) | host
	return netip.AddrFrom4([4]byte{byte(value >> 24), byte(value >> 16), byte(value >> 8), byte(value)})
}

// warmTargets lists the addresses an ARP warm touches: every host of each private IPv4 interface subnet of /22 or
// smaller, else the /24 around the machine's address; never the machine itself, the network or broadcast address,
// at most MaxItems in all.
func warmTargets(own []netip.Prefix) []netip.Addr {
	var targets []netip.Addr
	seen := map[netip.Addr]bool{}
	for _, prefix := range own {
		if !prefix.Addr().Is4() || !prefix.Addr().IsPrivate() || prefix.Bits() > 30 {
			continue
		}
		span := prefix.Masked()
		if prefix.Bits() < 22 {
			span = netip.PrefixFrom(prefix.Addr(), 24).Masked()
		}
		last := Broadcast(span)
		for addr := span.Addr().Next(); addr.IsValid() && addr != last; addr = addr.Next() {
			if len(targets) >= MaxItems {
				return targets
			}
			if !seen[addr] && !ownAddress(addr, own) {
				seen[addr] = true
				targets = append(targets, addr)
			}
		}
	}
	return targets
}

// warmARP sends one UDP datagram to the discard port of each target, rate-limited, so the OS resolves (ARPs) each
// address and live hosts land in the neighbour table. Nothing listens for answers.
func warmARP(ctx context.Context, targets []netip.Addr) error {
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return fmt.Errorf("open the ARP warm socket: %w", err)
	}
	defer conn.Close()
	ticker := time.NewTicker(warmInterval)
	defer ticker.Stop()
	for _, target := range targets {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		_, _ = conn.WriteToUDPAddrPort([]byte{0}, netip.AddrPortFrom(target, 9)) // unreachable hosts fail; expected
	}
	return nil
}

// MagicPacket is the Wake-on-LAN payload: six 0xFF bytes then the MAC sixteen times.
func MagicPacket(mac net.HardwareAddr) ([]byte, error) {
	if len(mac) != 6 {
		return nil, errors.New("Wake-on-LAN needs a 6-byte MAC address")
	}
	packet := make([]byte, 0, 102)
	packet = append(packet, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff)
	for range 16 {
		packet = append(packet, mac...)
	}
	return packet, nil
}

// wakeRoute picks the interface address whose IPv4 subnet holds target and that subnet's broadcast address.
func wakeRoute(target netip.Addr, own []netip.Prefix) (netip.Addr, netip.Addr, error) {
	target = target.Unmap()
	if nativeprivate.RefusedLANAddress(target) {
		return netip.Addr{}, netip.Addr{}, fmt.Errorf("%w: Wake-on-LAN never targets %s", ErrRefusedTarget, target)
	}
	for _, prefix := range own {
		if target.Is4() && prefix.Addr().Is4() && prefix.Bits() <= 30 && prefix.Contains(target) {
			return prefix.Addr(), Broadcast(prefix), nil
		}
	}
	return netip.Addr{}, netip.Addr{}, fmt.Errorf("no network of this machine holds %s; Wake-on-LAN only reaches the machine's own IPv4 subnets", target)
}

// Wake sends a magic packet for mac to the broadcast address of this machine's subnet that holds target, UDP port 9.
// Prior art: tailscale feature/wakeonlan (source bound to the interface address, one packet per interface).
func Wake(mac net.HardwareAddr, target netip.Addr) error {
	packet, err := MagicPacket(mac)
	if err != nil {
		return err
	}
	own, err := InterfacePrefixes()
	if err != nil {
		return err
	}
	source, broadcast, err := wakeRoute(target, own)
	if err != nil {
		return err
	}
	conn, err := net.DialUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(source, 0)), net.UDPAddrFromAddrPort(netip.AddrPortFrom(broadcast, 9)))
	if err != nil {
		return fmt.Errorf("open the Wake-on-LAN socket on %s: %w", source, err)
	}
	defer conn.Close()
	if _, err := conn.Write(packet); err != nil {
		return fmt.Errorf("send the Wake-on-LAN packet to %s: %w", broadcast, err)
	}
	return nil
}
