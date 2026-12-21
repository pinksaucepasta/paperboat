// Package localdns answers DNS for the local access domain on 127.100.0.53 (machineloopback.LocalDNS): a published
// LAN service's name gets the address the machine guard claimed for it, every other name under the domain the
// browser gateway (the same answer as the domain's public wildcard), and any other name REFUSED. The OS split-DNS
// configuration (ResolverConfig) sends only the domain here.
//
// Prior art: tailscale net/dns/resolver/tsdns.go (an in-process resolver answering only its own names and
// refusing the rest), teleport lib/vnet/dns (per-zone answers, everything else forwarded or refused).
package localdns

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"golang.org/x/net/dns/dnsmessage"
)

// ProbeLabel is the name pb doctor resolves (<ProbeLabel>.<domain>): only this server answers it, with its own
// address, so a reply proves the OS sends the domain here and not to the public wildcard.
const ProbeLabel = "_local-dns"

const (
	// maxMessage bounds a query (UDP datagram or TCP message); a real query is far below it.
	maxMessage = 1232
	// maxAddresses bounds the answers for one name (several OS users may publish one name at different addresses).
	maxAddresses = 4
	// maxTCPConnections, tcpIdle and maxTCPQueries bound the TCP side.
	maxTCPConnections = 64
	tcpIdle           = 5 * time.Second
	maxTCPQueries     = 32
	// queriesPerSecond and burst bound the whole server; above them queries are dropped (UDP) or the connection
	// closed (TCP). systemd-resolved sends every query of the host here when this is a global server.
	queriesPerSecond = 2000
	burst            = 4000
	answerTTL        = 10
)

// Zone is what the server answers: the local access domains it serves and the published LAN service names.
type Zone struct {
	Domains  []string                // lower case, no trailing dot
	Services map[string][]netip.Addr // full lower-case name -> claimed /17 addresses
}

// Server answers queries for the current Zone. The zero value refuses everything until Update.
type Server struct {
	zone    atomic.Pointer[Zone]
	limiter limiter
}

// Update replaces the zone at once; queries in flight finish with the old one.
func (s *Server) Update(zone Zone) {
	clean := Zone{Services: make(map[string][]netip.Addr, len(zone.Services))}
	for _, domain := range zone.Domains {
		if domain = strings.ToLower(strings.TrimSuffix(domain, ".")); domain != "" {
			clean.Domains = append(clean.Domains, domain)
		}
	}
	for name, addrs := range zone.Services {
		var kept []netip.Addr
		for _, addr := range addrs {
			if addr.Is4() && len(kept) < maxAddresses {
				kept = append(kept, addr)
			}
		}
		clean.Services[strings.ToLower(strings.TrimSuffix(name, "."))] = kept
	}
	s.zone.Store(&clean)
}

// Serve answers on udp and tcp until ctx ends or either side fails; it closes both before it returns, so the caller
// can bind again.
func (s *Server) Serve(ctx context.Context, udp net.PacketConn, tcp net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { udp.Close(); tcp.Close() })
	defer stop()
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() { defer safego.Report(); defer wg.Done(); errs <- s.serveUDP(udp); cancel() }()
	go func() { defer safego.Report(); defer wg.Done(); errs <- s.serveTCP(ctx, tcp); cancel() }()
	wg.Wait()
	close(errs)
	var joined error
	for err := range errs {
		joined = errors.Join(joined, err)
	}
	if joined == nil {
		return context.Cause(ctx)
	}
	return joined
}

func (s *Server) serveUDP(conn net.PacketConn) error {
	buffer := make([]byte, maxMessage+1)
	for {
		n, from, err := conn.ReadFrom(buffer)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				continue
			}
			return err
		}
		if n > maxMessage || !s.limiter.allow(time.Now()) {
			continue
		}
		if reply := s.Answer(buffer[:n]); reply != nil {
			_, _ = conn.WriteTo(reply, from) // a lost reply is retried by the client
		}
	}
}

func (s *Server) serveTCP(ctx context.Context, listener net.Listener) error {
	slots := make(chan struct{}, maxTCPConnections)
	for {
		conn, err := listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return nil
			}
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				continue
			}
			return err
		}
		select {
		case slots <- struct{}{}:
		default:
			conn.Close() // at the bound: the client retries
			continue
		}
		go func() {
			defer safego.Report()
			defer func() { <-slots }()
			s.serveStream(conn)
		}()
	}
}

func (s *Server) serveStream(conn net.Conn) {
	defer conn.Close()
	var size [2]byte
	message := make([]byte, maxMessage)
	for range maxTCPQueries {
		_ = conn.SetDeadline(time.Now().Add(tcpIdle))
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return
		}
		n := int(binary.BigEndian.Uint16(size[:]))
		if n == 0 || n > maxMessage || !s.limiter.allow(time.Now()) {
			return
		}
		if _, err := io.ReadFull(conn, message[:n]); err != nil {
			return
		}
		reply := s.Answer(message[:n])
		if reply == nil {
			return
		}
		framed := binary.BigEndian.AppendUint16(make([]byte, 0, 2+len(reply)), uint16(len(reply)))
		if _, err := conn.Write(append(framed, reply...)); err != nil {
			return
		}
	}
}

// Answer builds the reply to one query, or nil when the message gets no reply (not a query, or unreadable).
func (s *Server) Answer(query []byte) []byte {
	var parser dnsmessage.Parser
	header, err := parser.Start(query)
	if err != nil || header.Response {
		return nil
	}
	reply := dnsmessage.Header{ID: header.ID, Response: true, OpCode: header.OpCode, RecursionDesired: header.RecursionDesired}
	if header.OpCode != 0 {
		return build(reply, nil, dnsmessage.RCodeNotImplemented)
	}
	questions, err := parser.AllQuestions()
	if err != nil || len(questions) != 1 {
		return build(reply, nil, dnsmessage.RCodeFormatError)
	}
	question := questions[0]
	name := strings.ToLower(strings.TrimSuffix(question.Name.String(), "."))
	zone := s.zone.Load()
	if zone == nil || question.Class != dnsmessage.ClassINET || !inDomains(name, zone.Domains) {
		return build(reply, &question, dnsmessage.RCodeRefused)
	}
	reply.Authoritative = true
	if question.Type != dnsmessage.TypeA {
		return build(reply, &question, dnsmessage.RCodeSuccess) // no data: IPv4 only, as the public wildcard
	}
	return build(reply, &question, dnsmessage.RCodeSuccess, zone.answer(name)...)
}

// answer is the A records of a name inside the zone's domains.
func (z *Zone) answer(name string) []netip.Addr {
	if addrs, ok := z.Services[name]; ok {
		return addrs
	}
	if label, _, ok := strings.Cut(name, "."); ok && label == ProbeLabel {
		return []netip.Addr{machineloopback.LocalDNS.Addr()}
	}
	return []netip.Addr{netip.MustParseAddr(splitdns.BrowserGatewayIP)}
}

func inDomains(name string, domains []string) bool {
	for _, domain := range domains {
		if name == domain || strings.HasSuffix(name, "."+domain) {
			return true
		}
	}
	return false
}

func build(header dnsmessage.Header, question *dnsmessage.Question, rcode dnsmessage.RCode, addrs ...netip.Addr) []byte {
	header.RCode = rcode
	builder := dnsmessage.NewBuilder(make([]byte, 0, 128), header)
	builder.EnableCompression()
	if question != nil {
		if builder.StartQuestions() != nil || builder.Question(*question) != nil {
			return nil
		}
		if builder.StartAnswers() != nil {
			return nil
		}
		for _, addr := range addrs {
			resource := dnsmessage.ResourceHeader{Name: question.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: answerTTL}
			if builder.AResource(resource, dnsmessage.AResource{A: addr.As4()}) != nil {
				return nil
			}
		}
	}
	reply, err := builder.Finish()
	if err != nil {
		return nil
	}
	return reply
}

// limiter is a token bucket for the whole server.
type limiter struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
}

func (l *limiter) allow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last.IsZero() {
		l.tokens = burst
	} else {
		l.tokens = min(burst, l.tokens+now.Sub(l.last).Seconds()*queriesPerSecond)
	}
	l.last = now
	if l.tokens < 1 {
		return false
	}
	l.tokens--
	return true
}
