package lanscan

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/neterr"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/ipv4"
)

// mdnsTypes are the service types every scan asks for. Answers carry PTR → instance, and as additionals the instance's
// SRV (host, port) and TXT and the host's A/AAAA records.
var mdnsTypes = []string{"_ssh._tcp", "_sftp-ssh._tcp", "_http._tcp", "_https._tcp", "_smb._tcp", "_afpovertcp._tcp", "_rfb._tcp",
	"_ipp._tcp", "_printer._tcp", "_workstation._tcp", "_device-info._tcp", "_googlecast._tcp", "_airplay._tcp", "_hap._tcp"}

// mdnsNameTypes are asked for as well when a scan looks for names; the last one answers with the types there are, and
// those not listed here are asked for next.
var mdnsNameTypes = []string{"_raop._tcp", "_companion-link._tcp", "_androidtvremote2._tcp", "_sonos._tcp", "_spotify-connect._tcp", "_ipps._tcp",
	"_pdl-datastream._tcp", "_hue._tcp", "_esphomelib._tcp", "_matter._tcp", "_hap._udp", "_amzn-wplay._tcp", "_nvstream._tcp", mdnsAllTypes}

const (
	mdnsAllTypes  = "_services._dns-sd._udp"
	mdnsMoreAfter = time.Second // of the wait: the types heard of by then are asked for
	mdnsMoreTypes = 14
)

var mdnsGroup = netip.AddrPortFrom(netip.AddrFrom4([4]byte{224, 0, 0, 251}), 5353)

type mdnsHint struct {
	facts
	services []wire.MDNSService
}

// mdnsAnswers accumulates the records of every response before they are joined per IP.
type mdnsAnswers struct {
	hosts     map[string][]netip.Addr  // host name → addresses (A/AAAA)
	instances map[string]*mdnsInstance // by name in lower case
	types     map[string]bool          // service types there are
	pairs     int                      // records kept, bounded
}

// mdnsInstance is one announced service: of the PTR, SRV and TXT records only the first of each counts.
type mdnsInstance struct {
	name   string
	host   string
	port   int
	txt    []string
	source netip.Addr // the responder, used when no address record names the host
}

func newMDNSAnswers() *mdnsAnswers {
	return &mdnsAnswers{hosts: map[string][]netip.Addr{}, instances: map[string]*mdnsInstance{}, types: map[string]bool{}}
}

const maxRecords = 4 * MaxItems

// mdnsQuery builds one legacy-unicast query (source port is not 5353, so responders answer to it directly, RFC 6762
// §6.7) asking PTR for types with the unicast-response bit. A list of types stays under 512 bytes, which any responder reads.
func mdnsQuery(types []string) ([]byte, error) {
	builder := dnsmessage.NewBuilder(nil, dnsmessage.Header{})
	builder.EnableCompression()
	if err := builder.StartQuestions(); err != nil {
		return nil, err
	}
	for _, kind := range types {
		name, err := dnsmessage.NewName(kind + ".local.")
		if err != nil {
			return nil, err
		}
		if err := builder.Question(dnsmessage.Question{Name: name, Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET | 1<<15}); err != nil {
			return nil, err
		}
	}
	return builder.Finish()
}

// queryMDNS sends the query from every up, multicast-capable IPv4 interface and collects answers for wait, from hosts on
// this machine's own networks only. whole also asks for the types that mostly tell names, and for all others there are.
func queryMDNS(ctx context.Context, own []netip.Prefix, wait time.Duration, whole bool) (map[netip.Addr]*mdnsHint, error) {
	query, err := mdnsQuery(mdnsTypes)
	if err != nil {
		return nil, err
	}
	queries := [][]byte{query}
	if whole {
		if query, err = mdnsQuery(mdnsNameTypes); err != nil {
			return nil, err
		}
		queries = append(queries, query)
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	answers := newMDNSAnswers()
	packets := make(chan mdnsPacket, 64)
	done := make(chan struct{})
	defer close(done) // readers still running stop sending once their socket closes
	var failures error
	var conns []*net.UDPConn
	blocked := false
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagMulticast == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		conn, err := multicastSend(iface, mdnsGroup, 255, queries...)
		if err != nil {
			failures = errors.Join(failures, err)
			blocked = blocked || iface.Flags&net.FlagBroadcast != 0 && blockedByOS(err)
			continue
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(deadline)
		conns = append(conns, conn)
		go readPackets(conn, mdnsGroup.Port(), packets, done)
	}
	if len(conns) == 0 && blocked {
		return nil, ErrLocalNetworkBlocked
	}
	if len(conns) == 0 {
		return nil, errors.Join(errors.New("no interface could send an mDNS query"), failures)
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	more := time.NewTimer(mdnsMoreAfter)
	defer more.Stop()
	for ended := 0; ended < len(conns); {
		select {
		case <-ctx.Done():
			return answers.hints(), nil
		case <-timer.C:
			return answers.hints(), nil
		case <-more.C:
			if types := answers.moreTypes(); whole && len(types) > 0 {
				if query, err := mdnsQuery(types); err == nil {
					for _, conn := range conns {
						_, _ = conn.WriteToUDPAddrPort(query, mdnsGroup)
					}
				}
			}
		case packet, ok := <-packets:
			if !ok || packet.payload == nil {
				ended++
				continue
			}
			if onOwnSubnet(packet.source, own) {
				answers.add(packet.source, packet.payload)
			}
		}
	}
	return answers.hints(), nil
}

// blockedByOS: without the person's permission macOS fails every send to the local network at once with "no route to
// host" (measured on macOS 26.7 and 27.0); a multicast send never waits for a host, so nothing else gives that answer.
func blockedByOS(err error) bool { return runtime.GOOS == "darwin" && neterr.Unreachable(err) }

type mdnsPacket struct {
	source  netip.Addr
	payload []byte // nil: this reader ended
}

// multicastSend opens a socket on iface's first IPv4 address and sends messages to group out of iface.
func multicastSend(iface net.Interface, group netip.AddrPort, ttl int, messages ...[]byte) (*net.UDPConn, error) {
	addrs, err := iface.Addrs()
	if err != nil {
		return nil, err
	}
	for _, addr := range addrs {
		network, ok := addr.(*net.IPNet)
		if !ok {
			continue
		}
		ip, valid := netip.AddrFromSlice(network.IP)
		if !valid || !ip.Unmap().Is4() || ip.Unmap().IsLinkLocalUnicast() {
			continue
		}
		conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip.Unmap(), 0)))
		if err != nil {
			return nil, err
		}
		packetConn := ipv4.NewPacketConn(conn)
		if err := packetConn.SetMulticastInterface(&iface); err != nil {
			conn.Close()
			return nil, err
		}
		_ = packetConn.SetMulticastTTL(ttl)
		for _, message := range messages {
			if _, err := conn.WriteToUDPAddrPort(message, group); err != nil {
				conn.Close()
				return nil, err
			}
		}
		return conn, nil
	}
	return nil, errors.New("interface " + iface.Name + " has no IPv4 address")
}

// readPackets hands on what arrives, from port only unless that is 0.
func readPackets(conn *net.UDPConn, port uint16, packets chan<- mdnsPacket, done <-chan struct{}) {
	send := func(packet mdnsPacket) bool {
		select {
		case packets <- packet:
			return true
		case <-done:
			return false
		}
	}
	defer send(mdnsPacket{})
	for range MaxItems { // bounded: one reader never takes more than this many packets
		buffer := make([]byte, 9000)
		n, source, err := conn.ReadFromUDPAddrPort(buffer)
		if err == nil && port != 0 && source.Port() != port {
			continue // not an mDNS responder (RFC 6762 section 6)
		}
		if err != nil || !send(mdnsPacket{source: source.Addr().Unmap(), payload: buffer[:n]}) {
			return
		}
	}
}

// add keeps the records of one response; anything malformed ends that packet's parse.
func (a *mdnsAnswers) add(source netip.Addr, payload []byte) {
	undotLabels(payload)
	var parser dnsmessage.Parser
	if header, err := parser.Start(payload); err != nil || !header.Response || header.OpCode != 0 || parser.SkipAllQuestions() != nil {
		return
	}
	for section := 0; section < 3; section++ {
		for a.pairs < maxRecords {
			var header dnsmessage.ResourceHeader
			var err error
			var skip func() error
			switch section {
			case 0:
				header, err = parser.AnswerHeader()
				skip = parser.SkipAnswer
			case 1:
				header, err = parser.AuthorityHeader()
				skip = parser.SkipAuthority
			default:
				header, err = parser.AdditionalHeader()
				skip = parser.SkipAdditional
			}
			if errors.Is(err, dnsmessage.ErrSectionDone) {
				break
			}
			if err != nil {
				return
			}
			if !a.record(source, header, &parser, skip) {
				return
			}
		}
	}
}

// record reads one resource body; false means the packet is malformed.
func (a *mdnsAnswers) record(source netip.Addr, header dnsmessage.ResourceHeader, parser *dnsmessage.Parser, skip func() error) bool {
	original := header.Name.String()
	name := strings.ToLower(original)
	switch header.Type {
	case dnsmessage.TypePTR:
		body, err := parser.PTRResource()
		if err != nil {
			return false
		}
		if target := body.PTR.String(); name == mdnsAllTypes+".local." {
			a.kind(strings.ToLower(target))
		} else {
			a.instance(target, source)
		}
	case dnsmessage.TypeTXT:
		body, err := parser.TXTResource()
		if err != nil {
			return false
		}
		if instance := a.instance(original, source); instance != nil && instance.txt == nil {
			instance.txt = body.TXT
		}
	case dnsmessage.TypeA:
		body, err := parser.AResource()
		if err != nil {
			return false
		}
		a.host(name, netip.AddrFrom4(body.A))
	case dnsmessage.TypeAAAA:
		body, err := parser.AAAAResource()
		if err != nil {
			return false
		}
		a.host(name, netip.AddrFrom16(body.AAAA))
	case dnsmessage.TypeSRV:
		body, err := parser.SRVResource()
		if err != nil {
			return false
		}
		if instance := a.instance(original, source); instance != nil && instance.port == 0 && body.Port > 0 {
			instance.host, instance.port, instance.source = strings.ToLower(body.Target.String()), int(body.Port), source
		}
	default:
		return skip() == nil
	}
	return true
}

func (a *mdnsAnswers) host(name string, addr netip.Addr) {
	addr = addr.Unmap()
	if !slices.Contains(a.hosts[name], addr) {
		a.hosts[name] = append(a.hosts[name], addr)
		a.pairs++
	}
}
