// Package lanscan runs on-demand discovery of the hosts on a machine's LAN for Services: the OS neighbour (ARP/NDP)
// table plus one-shot mDNS answers, what names them (mDNS, UPnP, the router, NetBIOS, the maker of the card), and an
// opt-in ARP warm of the machine's own private subnets. It never sweeps ports. It also sends Wake-on-LAN magic packets.
package lanscan

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	MaxItems     = 1024             // neighbours in one result (POST /v1/runtime-discoveries)
	MaxNames     = 8                // name hints per neighbour
	MaxDuration  = 20 * time.Second // one whole scan
	MaxReport    = 240 << 10        // JSON bytes of the items, under the server's 256 KiB body limit
	warmBudget   = 5 * time.Second  // of MaxDuration; a slow warm still leaves time to read the table
	mdnsWait     = 3 * time.Second  // how long mDNS answers are collected
	warmSettle   = time.Second      // after a warm, for ARP replies to land in the table
	warmInterval = 2 * time.Millisecond
)

// neighbor is one row of the OS neighbour table.
type neighbor struct {
	ip  netip.Addr
	mac net.HardwareAddr
}

// ErrLocalNetworkBlocked is macOS refusing this program its own network (Local Network privacy). A root launchd daemon is
// exempt; a program a person starts is not. Its text tells them what to do.
var ErrLocalNetworkBlocked = errors.New("macOS does not let Paperboat reach the devices on this Mac's network. On that Mac, open " +
	"System Settings > Privacy & Security > Local Network and turn on pb, or the app pb was started from. If it is already on, turn it off and on again")

// sources is where a scan reads from.
type sources struct {
	greet func(context.Context) error
	mdns  func(ctx context.Context, whole bool) (map[netip.Addr]*mdnsHint, error)
	table func() ([]neighbor, error)
	names *namer
}

// Scan reads the neighbour table and mDNS answers, bounded by MaxDuration and MaxItems. It greets every address nearby
// first (an ARP warm) when warm is set, and by itself when the table held no one but, at most, the router. It asks for the
// names of the devices that are new or were not asked for long. It fails when neither source answered or macOS blocks
// the local network.
func Scan(ctx context.Context, warm bool) ([]wire.Neighbor, error) {
	ctx, cancel := context.WithTimeout(ctx, MaxDuration)
	defer cancel()
	own, err := InterfacePrefixes()
	if err != nil {
		return nil, err
	}
	return scan(ctx, warm, own, sources{
		greet: func(ctx context.Context) error { return greet(ctx, own) },
		mdns: func(ctx context.Context, whole bool) (map[netip.Addr]*mdnsHint, error) {
			return queryMDNS(ctx, own, mdnsWait, whole)
		},
		table: readNeighbors,
		names: devices,
	})
}

func scan(ctx context.Context, warm bool, own []netip.Prefix, from sources) ([]wire.Neighbor, error) {
	before, _ := from.table() // failing again below, it is reported there
	whole := from.names.wants(before, own, time.Now())
	greeted := make(chan error, 1)
	greeted <- nil
	if warm { // beside mDNS: a sweep that answers a failed dial has to be quick
		<-greeted
		go func() { greeted <- from.greet(ctx) }()
	}
	upnp := make(chan map[netip.Addr]facts, 1)
	go func() { // beside mDNS, in the same time
		defer safego.Report()
		defer close(upnp)
		if whole {
			upnp <- from.names.ssdp(ctx, own)
		}
	}()
	hints, mdnsErr := from.mdns(ctx, whole)
	if err := <-greeted; err != nil {
		return nil, err
	}
	if errors.Is(mdnsErr, ErrLocalNetworkBlocked) {
		return nil, mdnsErr // what the table still holds could not be reached either
	}
	for {
		table, tableErr := from.table()
		if mdnsErr != nil && tableErr != nil {
			return nil, fmt.Errorf("read the neighbour table: %w; query mDNS: %w", tableErr, mdnsErr)
		}
		found := merge(table, hints, own, time.Now().UTC())
		if warm || len(found) > 1 {
			from.names.name(ctx, found, own, hints, <-upnp, whole, time.Now())
			return bounded(oneRow(found)), nil
		}
		warm = true
		if err := from.greet(ctx); err != nil {
			return nil, err
		}
	}
}

// greet warms the neighbour table and waits for the answers to land in it.
func greet(ctx context.Context, own []netip.Prefix) error {
	warmCtx, stop := context.WithTimeout(ctx, warmBudget)
	defer stop()
	if err := warmARP(warmCtx, warmTargets(own)); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(warmSettle):
		return nil
	}
}

// Lookup returns the MAC of one host on this machine's own IPv4 subnets, "" while the neighbour table has none. A host
// that is not in the table is sent one datagram first, so the system resolves it.
func Lookup(ctx context.Context, target netip.Addr) (string, error) {
	own, err := InterfacePrefixes()
	if err != nil {
		return "", err
	}
	return lookup(ctx, target, own, readNeighbors, func(ctx context.Context, target netip.Addr) error {
		return warmARP(ctx, []netip.Addr{target})
	})
}

func lookup(ctx context.Context, target netip.Addr, own []netip.Prefix, table func() ([]neighbor, error), greet func(context.Context, netip.Addr) error) (string, error) {
	target = target.Unmap()
	if !target.Is4() || refused(target) || ownAddress(target, own) || !onOwnSubnet(target, own) {
		return "", nil
	}
	for greeted := false; ; greeted = true {
		rows, err := table()
		if err != nil {
			return "", fmt.Errorf("read the neighbour table: %w", err)
		}
		for _, row := range rows {
			if row.ip.Unmap() == target {
				return row.mac.String(), nil
			}
		}
		if greeted {
			return "", nil
		}
		if err := greet(ctx, target); err != nil {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(warmSettle):
		}
	}
}

// merge joins table rows and mDNS hints by IP, drops what Services can never publish (this machine, loopback,
// link-local, multicast, broadcast, metadata) and bounds the result. An mDNS answer only names hosts on this
// machine's own subnets: a spoofed record cannot add a far address. The result stays within MaxItems.
func merge(table []neighbor, hints map[netip.Addr]*mdnsHint, own []netip.Prefix, now time.Time) []wire.Neighbor {
	byIP := map[netip.Addr]*wire.Neighbor{}
	get := func(ip netip.Addr) *wire.Neighbor {
		ip = ip.Unmap()
		if refused(ip) || ownAddress(ip, own) {
			return nil
		}
		if n := byIP[ip]; n != nil {
			return n
		}
		if len(byIP) >= MaxItems {
			return nil
		}
		n := &wire.Neighbor{IP: ip.String(), Names: []string{}, Sources: []string{}, MDNSServices: []wire.MDNSService{}, LastSeen: now}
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
		if !slices.Contains(n.Sources, "mdns") { // an IPv4-mapped AAAA record is the same host again
			n.Sources = append(n.Sources, "mdns")
		}
		for _, service := range hint.services {
			if len(n.MDNSServices) < wire.MaxMDNSServices && wire.MDNSHint(service) && !slices.Contains(n.MDNSServices, service) {
				n.MDNSServices = append(n.MDNSServices, service)
			}
		}
	}
	out := make([]wire.Neighbor, 0, len(byIP))
	for _, n := range byIP {
		out = append(out, *n)
	}
	slices.SortFunc(out, func(a, b wire.Neighbor) int {
		return netip.MustParseAddr(a.IP).Compare(netip.MustParseAddr(b.IP))
	})
	return out
}

// oneRow keeps one row of a device that is found at its IPv4 address and at IPv6 ones: the IPv4 one, with what the others told. A MAC
// with several IPv4 addresses can be several devices behind one, so its rows stay.
func oneRow(found []wire.Neighbor) []wire.Neighbor {
	four := map[string][]int{}
	for i, n := range found {
		if n.MAC != "" && netip.MustParseAddr(n.IP).Is4() {
			four[n.MAC] = append(four[n.MAC], i)
		}
	}
	out := slices.Clone(found)
	for _, n := range found {
		if at := four[n.MAC]; len(at) == 1 && netip.MustParseAddr(n.IP).Is6() {
			d := &out[at[0]]
			d.Vendor, d.Model, d.Kind = cmp.Or(d.Vendor, n.Vendor), cmp.Or(d.Model, n.Model), cmp.Or(d.Kind, n.Kind)
			d.Names, d.Sources = union(d.Names, n.Names), union(d.Sources, n.Sources)
			d.MDNSServices = union(d.MDNSServices, n.MDNSServices)
			d.Names, d.MDNSServices = d.Names[:min(len(d.Names), wire.MaxNeighborNames)], d.MDNSServices[:min(len(d.MDNSServices), wire.MaxMDNSServices)]
		}
	}
	return slices.DeleteFunc(out, func(n wire.Neighbor) bool {
		return len(four[n.MAC]) == 1 && netip.MustParseAddr(n.IP).Is6()
	})
}

func union[T comparable](have, more []T) []T {
	have = slices.Clone(have)
	for _, v := range more {
		if !slices.Contains(have, v) {
			have = append(have, v)
		}
	}
	return have
}

// bounded cuts what would not fit in a report.
func bounded(out []wire.Neighbor) []wire.Neighbor {
	size := 0
	for index, n := range out {
		encoded, _ := json.Marshal(n)
		if size += len(encoded) + 1; size > MaxReport {
			return out[:index]
		}
	}
	return out
}

func refused(ip netip.Addr) bool {
	_, refused := lanaddr.Blocked(ip)
	return refused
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
	return prefixesOf(addrs), nil
}

func prefixesOf(addrs []net.Addr) []netip.Prefix {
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
	return prefixes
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
	if refused(target) {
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
	conn, err := dialWake(target)
	if err != nil {
		return err
	}
	return SendWake(conn, mac)
}

// SendWake sends the packet for mac on a socket OpenWake or dialWake opened, and closes it.
func SendWake(conn net.Conn, mac net.HardwareAddr) error {
	defer conn.Close()
	packet, err := MagicPacket(mac)
	if err != nil {
		return err
	}
	if _, err := conn.Write(packet); err != nil {
		return fmt.Errorf("send the Wake-on-LAN packet to %s: %w", conn.RemoteAddr(), err)
	}
	return nil
}

func dialWake(target netip.Addr) (*net.UDPConn, error) {
	own, err := InterfacePrefixes()
	if err != nil {
		return nil, err
	}
	source, broadcast, err := wakeRoute(target, own)
	if err != nil {
		return nil, err
	}
	conn, err := net.DialUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(source, 0)), net.UDPAddrFromAddrPort(netip.AddrPortFrom(broadcast, 9)))
	if err != nil {
		return nil, fmt.Errorf("open the Wake-on-LAN socket on %s: %w", source, err)
	}
	return conn, nil
}
