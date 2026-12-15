//go:build linux || darwin || windows

package machineguard

import (
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"golang.org/x/net/dns/dnsmessage"
)

type serviceTestConn struct {
	controlConn
	id int
}

func newServiceTestGuard(t *testing.T) *guardServer {
	t.Helper()
	g := &guardServer{
		cfg:         Config{StateDir: testStateDir(t), LoopbackCIDR: "127.100.0.0/16"},
		reserved:    reservations{Names: map[string]string{}, Claims: map[string]claim{}, ServiceClaims: map[string]claim{}},
		names:       map[controlConn]map[string]string{},
		connections: map[controlConn]string{},
		leases:      map[string]*guardedLease{},
	}
	g.claims = &claimBook{Claims: g.reserved.Claims}
	g.serviceClaims = serviceBook(g.reserved.ServiceClaims, nil)
	return g
}

// A service's address comes from the /17 book: the server's address when it is free, else the lowest free one; a
// preferred address in the machine block or the local-services /24 is never claimed; one uid never gets another
// uid's address; and the per-user bound refuses beyond it.
func TestServiceClaimsAreInTheServiceBlock(t *testing.T) {
	book := serviceBook(map[string]claim{}, nil)
	now := time.Now()
	got, err := book.assign(claimKey{UID: "1000", Account: "acct", Machine: "svc-a"}, netip.MustParseAddr("127.100.130.7"), now)
	if err != nil || got != "127.100.130.7" {
		t.Fatalf("preferred: %q %v", got, err)
	}
	if again, _ := book.assign(claimKey{UID: "1000", Account: "acct", Machine: "svc-a"}, netip.MustParseAddr("127.100.130.7"), now); again != got {
		t.Fatalf("a repeated claim moved: %q", again)
	}
	other, err := book.assign(claimKey{UID: "1001", Account: "acct", Machine: "svc-a"}, netip.MustParseAddr("127.100.130.7"), now)
	if err != nil || other == got || other != "127.100.128.1" {
		t.Fatalf("another uid at a held address: %q %v", other, err)
	}
	for i, preferred := range []string{"127.100.1.9", "127.100.0.53", "127.100.128.0", "127.100.200.255"} {
		value, err := book.assign(claimKey{UID: "1000", Account: "acct", Machine: "svc-" + strconv.Itoa(i)}, netip.MustParseAddr(preferred), now)
		if err != nil || !validServiceAddress(netip.MustParseAddr(value)) || value == preferred {
			t.Fatalf("preferred %s gave %q %v", preferred, value, err)
		}
	}
	for i := 0; i <= maxUserServiceClaims; i++ {
		free := netip.AddrFrom4([4]byte{127, 100, byte(140 + i/254), byte(1 + i%254)}) // preferred and free: no scan
		if _, err := book.assign(claimKey{UID: "1002", Account: "acct", Machine: "s" + strconv.Itoa(i)}, free, now); err != nil {
			if !errors.Is(err, ErrListenerRefused) || countUID(book, "1002") != maxUserServiceClaims {
				t.Fatalf("claim %d: %v (held %d)", i, err, countUID(book, "1002"))
			}
			return
		}
	}
	t.Fatal("the per-user service claim bound was never reached")
}

func countUID(book *claimBook, uid string) int {
	n := 0
	for name := range book.Claims {
		if key, ok := parseClaimKey(name); ok && key.UID == uid {
			n++
		}
	}
	return n
}

// A service listener request is refused before any bind unless it names an account and a service, a
// <service>.<machine>.<domain> name with a non-numeric label, a /17 address and a real port.
func TestGuardRefusesInvalidServiceListenerRequests(t *testing.T) {
	g := newServiceTestGuard(t)
	conn := &serviceTestConn{id: 1}
	name := "nas.home." + testBrowserDomain
	if _, err := g.assignClaim("1000", request{Operation: "acquire", Service: "svc", Hostname: name, IP: "127.100.128.5", Port: 22}); !errors.Is(err, ErrListenerRefused) {
		t.Fatalf("a request without an account: %v", err)
	}
	if _, err := g.assignClaim("1000", request{Operation: "acquire", Account: "acct", Machine: "m", Service: "svc", Hostname: name, IP: "127.100.128.5", Port: 22}); !errors.Is(err, ErrListenerRefused) {
		t.Fatalf("a request naming a machine and a service: %v", err)
	}
	in, err := g.assignClaim("1000", request{Operation: "acquire", Account: "acct", Service: "svc", Hostname: name, IP: "127.100.128.5", Port: 22})
	if err != nil || in.IP != "127.100.128.5" {
		t.Fatalf("claim: %+v %v", in, err)
	}
	for label, bad := range map[string]request{
		"machine name":    {Hostname: "home." + testBrowserDomain, IP: "127.100.128.5", Port: 22},
		"numeric label":   {Hostname: "22.home." + testBrowserDomain, IP: "127.100.128.5", Port: 22},
		"other domain":    {Hostname: "nas.home.example.org", IP: "127.100.128.5", Port: 22},
		"three labels":    {Hostname: "a.nas.home." + testBrowserDomain, IP: "127.100.128.5", Port: 22},
		"machine address": {Hostname: name, IP: "127.100.1.5", Port: 22},
		"dns address":     {Hostname: name, IP: "127.100.0.53", Port: 22},
		"port 0":          {Hostname: name, IP: "127.100.128.5", Port: 0},
		"port 65536":      {Hostname: name, IP: "127.100.128.5", Port: 65536},
	} {
		bad.Operation, bad.Account, bad.Service = "acquire", "acct", "svc"
		if _, err := g.handle(t.Context(), conn, "1000", bad); !errors.Is(err, errInvalidService) {
			t.Errorf("%s: %v", label, err)
		}
	}
	if len(g.leases) != 0 {
		t.Fatalf("a refused request left a lease: %v", g.leases)
	}
}

// A served service name is published with its /17 address and answered by the local DNS server; a service name at
// a machine address is refused, and a withdrawn connection takes its names out of DNS.
func TestServiceNamesArePublishedAndAnsweredByTheLocalDNS(t *testing.T) {
	g := newServiceTestGuard(t)
	g.dns = &localDNS{domain: make(chan string, 1)}
	a, b := &serviceTestConn{id: 1}, &serviceTestConn{id: 2}
	g.connections[a], g.connections[b] = "1000", "1001"
	name := "nas.home." + testBrowserDomain
	g.leases["a"] = &guardedLease{hostname: name, ip: "127.100.128.5", port: 22, owner: a, uid: "1000", service: "svc"}
	g.leases["b"] = &guardedLease{hostname: name, ip: "127.100.128.9", port: 22, owner: b, uid: "1001", service: "svc"}
	if _, err := g.handle(t.Context(), a, "1000", request{Operation: "names", Names: map[string]string{name: "127.100.1.5"}}); err == nil {
		t.Fatal("a service name at a machine address was published")
	}
	for conn, ip := range map[controlConn]string{a: "127.100.128.5", b: "127.100.128.9"} {
		if _, err := g.handle(t.Context(), conn, g.connections[conn], request{Operation: "names", Names: map[string]string{name: ip}}); err != nil {
			t.Fatalf("publish %s: %v", ip, err)
		}
	}
	if got := answerA(t, g, name); !slices.Equal(got, []string{"127.100.128.5", "127.100.128.9"}) {
		t.Fatalf("answers %v", got)
	}
	if domain := <-g.dns.domain; domain != testBrowserDomain {
		t.Fatalf("configured domain %q", domain)
	}
	if _, err := g.handle(t.Context(), a, "1000", request{Operation: "names", Names: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	if got := answerA(t, g, name); !slices.Equal(got, []string{"127.100.128.9"}) {
		t.Fatalf("after withdrawal: %v", got)
	}
}

func answerA(t *testing.T, g *guardServer, name string) []string {
	t.Helper()
	builder := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 7, RecursionDesired: true})
	_ = builder.StartQuestions()
	_ = builder.Question(dnsmessage.Question{Name: dnsmessage.MustNewName(name + "."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET})
	query, _ := builder.Finish()
	var reply dnsmessage.Message
	if err := reply.Unpack(g.dns.server.Answer(query)); err != nil || reply.RCode != dnsmessage.RCodeSuccess {
		t.Fatalf("reply %+v %v", reply.Header, err)
	}
	var got []string
	for _, answer := range reply.Answers {
		a := answer.Body.(*dnsmessage.AResource).A
		got = append(got, netip.AddrFrom4(a).String())
	}
	return got
}

// Releasing services: absent ones are held (and keep their address for a return); an empty complete set holds them
// all; service leases are never handed to the next guard process.
func TestServiceClaimsReleaseAndHandover(t *testing.T) {
	g := newServiceTestGuard(t)
	for _, service := range []string{"s1", "s2"} {
		if _, err := g.assignClaim("1000", request{Operation: "acquire", Account: "acct", Service: service, Hostname: service + ".home." + testBrowserDomain, IP: "127.100.128.0", Port: 22}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.handle(t.Context(), nil, "1000", request{Operation: "service_claims", Account: "acct", Services: []string{"s1"}}); err != nil {
		t.Fatal(err)
	}
	held := func(service string) bool {
		return !g.serviceClaims.Claims[claimKey{UID: "1000", Account: "acct", Machine: service}.String()].HeldUntil.IsZero()
	}
	if held("s1") || !held("s2") {
		t.Fatalf("after releasing s2: %v", g.serviceClaims.Claims)
	}
	if _, err := g.handle(t.Context(), nil, "1000", request{Operation: "service_claims", Account: "acct"}); err != nil || !held("s1") {
		t.Fatalf("an empty set: %v %v", err, g.serviceClaims.Claims)
	}
	if _, err := g.handle(t.Context(), nil, "1000", request{Operation: "service_claims", Account: "acct", Services: make([]string, maxClaimServices+1)}); err == nil {
		t.Fatal("an oversized service set was accepted")
	}
	g.handingOver = true
	if g.keeps(&guardedLease{service: "s1"}) {
		t.Fatal("a service lease was kept for the next guard process")
	}
}

// A service's name is also its browser alias (the gateway serves <port>.<service>.<machine> at any port): the alias
// is accepted next to the service's own listener, authorizes certificates for the service and its machine, and a
// named alias with any other target stays refused.
func TestServiceBrowserAliasAuthorizesItsCertificate(t *testing.T) {
	g := newServiceTestGuard(t)
	conn := &serviceTestConn{id: 1}
	g.connections[conn] = "1000"
	name := "nas.home." + testBrowserDomain
	g.leases["gateway"] = &guardedLease{hostname: splitdns.BrowserGatewayHostname, ip: splitdns.BrowserGatewayIP, port: 443, owner: conn, uid: "1000"}
	g.leases["service"] = &guardedLease{hostname: name, ip: "127.100.130.7", port: 22, owner: conn, uid: "1000", service: "svc"}
	if err := g.replaceAliases(t.Context(), conn, "1000", map[string]string{name: splitdns.BrowserGatewayHostname}); err != nil {
		t.Fatalf("the service alias: %v", err)
	}
	if !g.certificateRequestAuthorizedDomain(conn, "1000", name, "home", testBrowserDomain) {
		t.Fatal("the service alias does not authorize its certificate")
	}
	if base, port, ok := splitdns.ParseServicePortHostname("8123."+name, testBrowserDomain); !ok || base != name || port != 8123 {
		t.Fatalf("service port host: %q %d %v", base, port, ok)
	}
	if g.certificateRequestAuthorizedDomain(conn, "1000", "cam.home."+testBrowserDomain, "home", testBrowserDomain) {
		t.Fatal("a name that is no alias was authorized")
	}
	if err := g.replaceAliases(t.Context(), conn, "1000", map[string]string{name: "other.home." + testBrowserDomain}); err == nil {
		t.Fatal("a named alias with a non-gateway, non-numeric target was accepted")
	}
}
