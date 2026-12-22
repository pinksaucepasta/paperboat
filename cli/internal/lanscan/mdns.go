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

// mdnsTypes are the service types asked for in one query. Answers carry PTR → instance, and as additionals the
// instance's SRV (host, port) and the host's A/AAAA records.
var mdnsTypes = []string{"_ssh._tcp", "_sftp-ssh._tcp", "_http._tcp", "_https._tcp", "_smb._tcp", "_afpovertcp._tcp", "_rfb._tcp",
	"_ipp._tcp", "_printer._tcp", "_workstation._tcp", "_device-info._tcp", "_googlecast._tcp", "_airplay._tcp", "_hap._tcp"}

var mdnsGroup = netip.AddrPortFrom(netip.AddrFrom4([4]byte{224, 0, 0, 251}), 5353)

type mdnsHint struct {
	names    []string
	services []wire.MDNSService
}

// mdnsAnswers accumulates the records of every response before they are joined per IP.
type mdnsAnswers struct {
	hosts map[string][]netip.Addr // host name → addresses (A/AAAA)
	srv   map[string]mdnsSRV      // instance name → SRV
	pairs int                     // records kept, bounded
}

type mdnsSRV struct {
	host   string
	port   int
	source netip.Addr // the responder, used when no address record names the host
}

const maxRecords = 4 * MaxItems

// mdnsQuery builds one legacy-unicast query (source port is not 5353, so responders answer to it directly, RFC 6762
// §6.7) asking PTR for every type in mdnsTypes with the unicast-response bit.
func mdnsQuery() ([]byte, error) {
	builder := dnsmessage.NewBuilder(nil, dnsmessage.Header{})
	if err := builder.StartQuestions(); err != nil {
		return nil, err
	}
	for _, kind := range mdnsTypes {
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
// this machine's own networks only.
func queryMDNS(ctx context.Context, own []netip.Prefix, wait time.Duration) (map[netip.Addr]*mdnsHint, error) {
	query, err := mdnsQuery()
	if err != nil {
		return nil, err
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	answers := &mdnsAnswers{hosts: map[string][]netip.Addr{}, srv: map[string]mdnsSRV{}}
	packets := make(chan mdnsPacket, 64)
	done := make(chan struct{})
	defer close(done) // readers still running stop sending once their socket closes
	var failures error
	listening, blocked := 0, false
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagMulticast == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		conn, err := mdnsSend(iface, query)
		if err != nil {
			failures = errors.Join(failures, err)
			blocked = blocked || iface.Flags&net.FlagBroadcast != 0 && blockedByOS(err)
			continue
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(deadline)
		listening++
		go mdnsRead(conn, packets, done)
	}
	if listening == 0 && blocked {
		return nil, ErrLocalNetworkBlocked
	}
	if listening == 0 {
		return nil, errors.Join(errors.New("no interface could send an mDNS query"), failures)
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	for ended := 0; ended < listening; {
		select {
		case <-ctx.Done():
			return answers.hints(), nil
		case <-timer.C:
			return answers.hints(), nil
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

// mdnsSend opens a socket on iface's first IPv4 address and sends query to the mDNS group out of iface.
func mdnsSend(iface net.Interface, query []byte) (*net.UDPConn, error) {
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
		_ = packetConn.SetMulticastTTL(255)
		if _, err := conn.WriteToUDPAddrPort(query, mdnsGroup); err != nil {
			conn.Close()
			return nil, err
		}
		return conn, nil
	}
	return nil, errors.New("interface " + iface.Name + " has no IPv4 address")
}

func mdnsRead(conn *net.UDPConn, packets chan<- mdnsPacket, done <-chan struct{}) {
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
		if err == nil && source.Port() != mdnsGroup.Port() {
			continue // not an mDNS responder (RFC 6762 section 6)
		}
		if err != nil || !send(mdnsPacket{source: source.Addr().Unmap(), payload: buffer[:n]}) {
			return
		}
	}
}

// add keeps the address and SRV records of one response; anything malformed ends that packet's parse.
func (a *mdnsAnswers) add(source netip.Addr, payload []byte) {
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
	name := strings.ToLower(header.Name.String())
	switch header.Type {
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
		if _, known := a.srv[name]; !known && body.Port > 0 {
			a.srv[name] = mdnsSRV{host: strings.ToLower(body.Target.String()), port: int(body.Port), source: source}
			a.pairs++
		}
	default:
		return skip() == nil
	}
	return true
}

func (a *mdnsAnswers) host(name string, addr netip.Addr) {
	if !slices.Contains(a.hosts[name], addr) {
		a.hosts[name] = append(a.hosts[name], addr)
		a.pairs++
	}
}

// hints joins the records per IP: each host name names its addresses; each SRV adds its service type and port to
// its host's addresses (or to the responder when no address record came).
func (a *mdnsAnswers) hints() map[netip.Addr]*mdnsHint {
	out := map[netip.Addr]*mdnsHint{}
	hint := func(addr netip.Addr) *mdnsHint {
		if out[addr] == nil {
			out[addr] = &mdnsHint{}
		}
		return out[addr]
	}
	for name, addrs := range a.hosts {
		for _, addr := range addrs {
			addName(hint(addr), hostLabel(name))
		}
	}
	for instance, srv := range a.srv {
		kind, ok := serviceType(instance)
		if !ok {
			continue
		}
		addrs := a.hosts[srv.host]
		if len(addrs) == 0 {
			addrs = []netip.Addr{srv.source}
		}
		for _, addr := range addrs {
			h := hint(addr)
			addName(h, hostLabel(srv.host))
			service := wire.MDNSService{Type: kind, Port: srv.port}
			if len(h.services) < wire.MaxMDNSServices && wire.MDNSHint(service) && !slices.Contains(h.services, service) {
				h.services = append(h.services, service)
			}
		}
	}
	return out
}

func addName(h *mdnsHint, name string) {
	if wire.NameHint(name) && len(h.names) < MaxNames && !slices.Contains(h.names, name) {
		h.names = append(h.names, name)
	}
}

// hostLabel turns "nas.local." into "nas" (a hint; .local names are never resolved by Paperboat).
func hostLabel(name string) string {
	return strings.TrimSuffix(strings.TrimSuffix(name, "."), ".local")
}

// serviceType returns "_ssh._tcp" for an instance name "my nas._ssh._tcp.local.".
func serviceType(instance string) (string, bool) {
	labels := strings.Split(strings.TrimSuffix(instance, "."), ".")
	if len(labels) < 4 || labels[len(labels)-1] != "local" || labels[len(labels)-2] != "_tcp" || !strings.HasPrefix(labels[len(labels)-3], "_") {
		return "", false
	}
	return labels[len(labels)-3] + "._tcp", true
}
