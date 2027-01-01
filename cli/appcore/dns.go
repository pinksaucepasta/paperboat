//go:build linux

package appcore

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	"golang.org/x/net/dns/dnsmessage"
)

// resolverDNS answers the device's DNS at 100.127.0.1. Names under the local-access domain are answered here
// (<alias>.<domain> is the machine's 100.127.x.y, any deeper name is the gateway), and so are the machines' names under
// every domain the server lists (domains.go). Every other name is forwarded to the underlying network's DNS servers.
type resolverDNS struct {
	core      *Core
	exitTakes func(name string) (takes, carried bool) // the exit node resolves this name (exit.go)
	exitNames *exitNames

	refreshMu   sync.Mutex
	lastRefresh time.Time
}

// Short TTLs: answers are local and cheap, while a cached one keeps a renamed or switched-away machine's address alive
// in browsers for the whole TTL.
const (
	localTTL         = 5                // positive answers
	negativeTTL      = 10               // NXDOMAIN and no-data, through the SOA's TTL and minimum (RFC 2308)
	dnsIdle          = 10 * time.Second // a TCP DNS connection waits this long for its next query
	dnsUDPWait       = 2 * time.Second
	upstreamTimeout  = 3 * time.Second
	inventoryRefresh = 15 * time.Second
	maxDNSMessage    = 4096
)

// serveUDP answers the one query of a flow: Android's resolver uses a new socket per query, so holding the flow open
// for more would only hold a slot.
func (d *resolverDNS) serveUDP(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	buf := make([]byte, maxDNSMessage)
	_ = conn.SetReadDeadline(time.Now().Add(dnsUDPWait))
	n, err := conn.Read(buf)
	if err != nil {
		return
	}
	if reply := d.answer(ctx, buf[:n], "udp"); reply != nil {
		_, _ = conn.Write(reply)
	}
}

func (d *resolverDNS) serveTCP(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	for ctx.Err() == nil {
		_ = conn.SetReadDeadline(time.Now().Add(dnsIdle))
		query, err := readTCPMessage(conn)
		if err != nil {
			return
		}
		reply := d.answer(ctx, query, "tcp")
		if reply == nil {
			return
		}
		if err := writeTCPMessage(conn, reply); err != nil {
			return
		}
	}
}

func readTCPMessage(r io.Reader) ([]byte, error) {
	var size [2]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return nil, err
	}
	n := int(binary.BigEndian.Uint16(size[:]))
	if n == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	message := make([]byte, n)
	_, err := io.ReadFull(r, message)
	return message, err
}

func writeTCPMessage(w io.Writer, message []byte) error {
	framed := make([]byte, 2+len(message))
	binary.BigEndian.PutUint16(framed, uint16(len(message)))
	copy(framed[2:], message)
	_, err := w.Write(framed)
	return err
}

// answer returns the reply to one query, or nil to drop a message that is not a query.
func (d *resolverDNS) answer(ctx context.Context, query []byte, network string) []byte {
	var parser dnsmessage.Parser
	header, err := parser.Start(query)
	if err != nil || header.Response {
		return nil
	}
	question, err := parser.Question()
	if err != nil {
		return reply(header, nil, dnsmessage.RCodeFormatError, "", nil)
	}
	name := strings.ToLower(strings.TrimSuffix(question.Name.String(), "."))
	domain := d.core.inventory.localDomain()
	labels, ours := strings.TrimSuffix(strings.TrimSuffix(name, domain), "."), domain != "" && (name == domain || strings.HasSuffix(name, "."+domain))
	names := d.core.inventory.endings()
	if other := names.DomainOf(name); !ours && other != "" {
		domain = other
		labels, ours = names.Cut(name) // a name there that is no machine's is the user's own: the network's DNS answers it
	}
	if !ours {
		takes, carried := false, false
		if d.exitTakes != nil {
			takes, carried = d.exitTakes(name)
		}
		if !takes {
			return d.forward(ctx, query, header, question, network)
		}
		if !carried || question.Type != dnsmessage.TypeA && question.Type != dnsmessage.TypeALL {
			return reply(header, &question, dnsmessage.RCodeSuccess, "", nil) // reached over IPv4, by name
		}
		addr := d.exitNames.address(name)
		return reply(header, &question, dnsmessage.RCodeSuccess, "", &addr)
	}
	addr, found := d.lookup(ctx, labels)
	if !found {
		return reply(header, &question, dnsmessage.RCodeNameError, domain, nil)
	}
	if question.Type != dnsmessage.TypeA && question.Type != dnsmessage.TypeALL {
		return reply(header, &question, dnsmessage.RCodeSuccess, domain, nil) // the name exists, with IPv4 only
	}
	return reply(header, &question, dnsmessage.RCodeSuccess, domain, &addr)
}

// lookup maps the labels left of the domain: "" is the gateway, "<alias>" the machine, a published LAN host its own
// address, any other "<x>.<alias>" the gateway, where <alias> can be a service's short name.
func (d *resolverDNS) lookup(ctx context.Context, labels string) (netip.Addr, bool) {
	if labels == "" {
		return vpnGateway, true
	}
	if addr, ok := d.core.inventory.lanNamed(labels + "." + d.core.inventory.localDomain()); ok {
		return addr, true
	}
	if ip, machine, ok := lanaddr.CutHostLabels(labels); ok {
		return d.core.useSubnetHost(ctx, ip, machine)
	}
	alias, deeper := labels, false
	if i := strings.LastIndexByte(labels, '.'); i >= 0 {
		alias, deeper = labels[i+1:], true
	}
	addr, ok := d.named(alias)
	// A machine or service added since the last list, or one that is back.
	if (!ok || d.core.inventory.offlineName(labels+"."+d.core.inventory.localDomain()) != nil) && d.reread(ctx) {
		addr, ok = d.named(alias)
	}
	if !ok {
		return netip.Addr{}, false
	}
	if deeper {
		return vpnGateway, true
	}
	return addr, addr.IsValid()
}

// named is the address of the machine named alias, invalid while it has none, or of the service with that short name.
func (d *resolverDNS) named(alias string) (netip.Addr, bool) {
	if m, ok := d.core.inventory.machineNamed(alias); ok {
		addr, _ := deviceAddress(m.AssignedIP)
		return addr, true
	}
	name := alias + "." + d.core.inventory.localDomain()
	if addr, ok := d.core.inventory.lanNamed(name); ok {
		return addr, true
	}
	_, isApp := d.core.inventory.browserRoutes()[name]                    // a port's: the gateway opens it
	return vpnGateway, isApp || d.core.inventory.offlineName(name) != nil // the gateway says it is offline
}

func (d *resolverDNS) refreshDue() bool {
	d.refreshMu.Lock()
	defer d.refreshMu.Unlock()
	if time.Since(d.lastRefresh) < inventoryRefresh {
		return false
	}
	d.lastRefresh = time.Now()
	return true
}

// reread reads the lists once more, at most every few seconds, and says whether it did.
func (d *resolverDNS) reread(ctx context.Context) bool {
	if !d.refreshDue() {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, _, _ = d.core.refreshInventory(ctx)
	return true
}

// rereadOffline is reread for a name answered as offline: its machine may be back.
func (d *resolverDNS) rereadOffline(ctx context.Context, name string) {
	if d.core.inventory.offlineName(name) != nil {
		d.reread(ctx)
	}
}

// reply builds the response; zone, the local domain for local answers, puts an SOA on a negative one.
func reply(query dnsmessage.Header, question *dnsmessage.Question, code dnsmessage.RCode, zone string, addr *netip.Addr) []byte {
	builder := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: query.ID, Response: true, Authoritative: question != nil && code != dnsmessage.RCodeServerFailure, RecursionDesired: query.RecursionDesired, RecursionAvailable: true, RCode: code})
	builder.EnableCompression()
	if question != nil {
		if builder.StartQuestions() != nil || builder.Question(*question) != nil {
			return nil
		}
		if addr != nil {
			if builder.StartAnswers() != nil || builder.AResource(dnsmessage.ResourceHeader{Name: question.Name, Class: dnsmessage.ClassINET, TTL: localTTL}, dnsmessage.AResource{A: addr.As4()}) != nil {
				return nil
			}
		}
		if zone != "" && addr == nil && (code == dnsmessage.RCodeNameError || code == dnsmessage.RCodeSuccess) {
			if builder.StartAuthorities() != nil || negativeSOA(&builder, zone) != nil {
				return nil
			}
		}
	}
	out, err := builder.Finish()
	if err != nil {
		return nil
	}
	return out
}

// negativeSOA adds the zone's SOA, whose only job is to bound negative caching to negativeTTL (RFC 2308).
func negativeSOA(builder *dnsmessage.Builder, zone string) error {
	name, err := dnsmessage.NewName(zone + ".")
	if err != nil {
		return err
	}
	return builder.SOAResource(dnsmessage.ResourceHeader{Name: name, Class: dnsmessage.ClassINET, TTL: negativeTTL}, dnsmessage.SOAResource{
		NS: name, MBox: name, Serial: 1, // no zone transfers: nothing compares serials
		Refresh: negativeTTL, Retry: negativeTTL, Expire: negativeTTL, MinTTL: negativeTTL,
	})
}

// forward sends the query to the underlying network's DNS servers in turn. This app is excluded from its own VPN, so
// these sockets use the real network.
func (d *resolverDNS) forward(ctx context.Context, query []byte, header dnsmessage.Header, question dnsmessage.Question, network string) []byte {
	for _, server := range d.core.upstreamDNS() {
		if response := exchange(ctx, network, server, query); response != nil {
			return response
		}
	}
	return reply(header, &question, dnsmessage.RCodeServerFailure, "", nil)
}

func exchange(ctx context.Context, network, server string, query []byte) []byte {
	ctx, cancel := context.WithTimeout(ctx, upstreamTimeout)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, network, server)
	if err != nil {
		return nil
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	if network == "tcp" {
		if writeTCPMessage(conn, query) != nil {
			return nil
		}
		response, err := readTCPMessage(conn)
		if err != nil {
			return nil
		}
		return response
	}
	if _, err := conn.Write(query); err != nil {
		return nil
	}
	buf := make([]byte, maxDNSMessage)
	n, err := conn.Read(buf)
	if err != nil || n < 12 || binary.BigEndian.Uint16(buf) != binary.BigEndian.Uint16(query) {
		return nil
	}
	return buf[:n]
}
