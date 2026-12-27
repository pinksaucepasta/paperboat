//go:build linux || darwin || windows

package machineguard

import (
	"errors"
	"net/netip"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

type serviceTestConn struct {
	controlConn
	id int
}

func newServiceTestGuard(t *testing.T) *guardServer {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the protected domain record needs an administrator on Windows; the checks are the same code on every system")
	}
	g := &guardServer{
		cfg:         Config{StateDir: testStateDir(t), LoopbackCIDR: "127.100.0.0/16"},
		reserved:    reservations{Names: map[string]string{}, Claims: map[string]claim{}},
		names:       map[controlConn]map[string]string{},
		connections: map[controlConn]string{},
		leases:      map[string]*guardedLease{},
	}
	g.claims = &claimBook{Claims: g.reserved.Claims}
	return g
}

// A service's claim (key service:<id>) holds an address in the /17: the server's address when it is free, else the
// lowest free one; a machine claim never gets a /17 address and a service claim never a machine one; one uid never
// gets another uid's address; and the per-user bound refuses beyond it.
func TestServiceClaimsAreInTheServiceBlock(t *testing.T) {
	book := &claimBook{Claims: map[string]claim{}}
	now := time.Now()
	nas := claimKey{UID: "1000", Account: "acct", Machine: ServiceClaimPrefix + "svc-a"}
	got, err := book.assign(nas, netip.MustParseAddr("127.100.130.7"), now)
	if err != nil || got != "127.100.130.7" {
		t.Fatalf("preferred: %q %v", got, err)
	}
	if again, _ := book.assign(nas, netip.MustParseAddr("127.100.130.7"), now); again != got {
		t.Fatalf("a repeated claim moved: %q", again)
	}
	other, err := book.assign(claimKey{UID: "1001", Account: "acct", Machine: nas.Machine}, netip.MustParseAddr("127.100.130.7"), now)
	if err != nil || other != "127.100.128.1" {
		t.Fatalf("another uid at a held address: %q %v", other, err)
	}
	for i, preferred := range []string{"127.100.1.9", "127.100.0.1", "127.100.128.0", "127.100.200.255"} {
		value, err := book.assign(claimKey{UID: "1000", Account: "acct", Machine: ServiceClaimPrefix + strconv.Itoa(i)}, netip.MustParseAddr(preferred), now)
		if err != nil || !validServiceAddress(netip.MustParseAddr(value)) || value == preferred {
			t.Fatalf("preferred %s gave %q %v", preferred, value, err)
		}
	}
	if machine, err := book.assign(claimKey{UID: "1000", Account: "acct", Machine: "m_1"}, netip.MustParseAddr("127.100.130.9"), now); err != nil || !validClaimAddress(netip.MustParseAddr(machine)) {
		t.Fatalf("a machine claim at a /17 preferred address: %q %v", machine, err)
	}
	for i := 0; i <= maxUserClaims; i++ {
		free := netip.AddrFrom4([4]byte{127, 100, byte(140 + i/254), byte(1 + i%254)}) // preferred and free: no scan
		if _, err := book.assign(claimKey{UID: "1002", Account: "acct", Machine: ServiceClaimPrefix + "s" + strconv.Itoa(i)}, free, now); err != nil {
			if !errors.Is(err, ErrListenerRefused) || countUID(book, "1002") != maxUserClaims {
				t.Fatalf("claim %d: %v (held %d)", i, err, countUID(book, "1002"))
			}
			return
		}
	}
	t.Fatal("the per-user claim bound was never reached")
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

// A service listener is an ordinary machine lease: its claim gives a /17 address, and the guard refuses before any
// bind a service name at a machine address, a machine name at a service address, numeric or deeper labels, and
// ports out of range.
func TestGuardRefusesInvalidServiceListenerRequests(t *testing.T) {
	g := newServiceTestGuard(t)
	conn := &serviceTestConn{id: 1}
	name := "nas.home." + testBrowserDomain
	in, err := g.assignClaim("1000", request{Operation: "acquire", Account: "acct", Machine: ServiceClaimPrefix + "svc", Hostname: name, IP: "127.100.128.5", Port: 22})
	if err != nil || in.IP != "127.100.128.5" {
		t.Fatalf("claim: %+v %v", in, err)
	}
	for label, bad := range map[string]request{
		"machine name at a service address": {Hostname: "home." + testBrowserDomain, IP: "127.100.128.5", Port: 22},
		"numeric label":                     {Hostname: "22.home." + testBrowserDomain, IP: "127.100.128.5", Port: 22},
		"other domain":                      {Hostname: "nas.home.example.org", IP: "127.100.128.5", Port: 22},
		"three labels":                      {Hostname: "a.nas.home." + testBrowserDomain, IP: "127.100.128.5", Port: 22},
		"service name at a machine address": {Hostname: name, IP: "127.100.1.5", Port: 22},
		"gateway address":                   {Hostname: name, IP: "127.100.0.1", Port: 22},
		"port 0":                            {Hostname: name, IP: "127.100.128.5", Port: 0},
		"port 65536":                        {Hostname: name, IP: "127.100.128.5", Port: 65536},
	} {
		bad.Operation = "acquire"
		if _, err := g.handle(t.Context(), conn, "1000", bad); err == nil || err.Error() != "invalid protected machine listener" {
			t.Errorf("%s: %v", label, err)
		}
	}
	if len(g.leases) != 0 {
		t.Fatalf("a refused request left a lease: %v", g.leases)
	}
}

// A served service name is published with its /17 address only.
func TestServiceNamesArePublishedAtServiceAddresses(t *testing.T) {
	g := newServiceTestGuard(t)
	conn := &serviceTestConn{id: 1}
	g.connections[conn] = "1000"
	name := "nas.home." + testBrowserDomain
	g.leases["a"] = &guardedLease{hostname: name, ip: "127.100.128.5", port: 22, owner: conn, uid: "1000"}
	if _, err := g.handle(t.Context(), conn, "1000", request{Operation: "names", Names: map[string]string{name: "127.100.1.5"}}); err == nil {
		t.Fatal("a service name at a machine address was published")
	}
	if _, err := g.handle(t.Context(), conn, "1000", request{Operation: "names", Names: map[string]string{name: "127.100.128.5"}}); err != nil || g.names[conn][name] != "127.100.128.5" {
		t.Fatalf("names %v: %v", g.names[conn], err)
	}
	// Its short name goes with it, to its address only, and is nobody else's: not a machine's, a port's or another service's.
	short := "nas." + testBrowserDomain
	if _, err := g.handle(t.Context(), conn, "1000", request{Operation: "names", Names: map[string]string{name: "127.100.128.5", short: "127.100.128.5"}}); err != nil || g.names[conn][short] != "127.100.128.5" {
		t.Fatalf("names %v: %v", g.names[conn], err)
	}
	for label, bad := range map[string]map[string]string{
		"another address":   {short: "127.100.128.6"},
		"a machine address": {short: "127.100.1.5"},
		"another name":      {"home." + testBrowserDomain: "127.100.128.5"},
		"a port":            {"22." + testBrowserDomain: "127.100.128.5"},
	} {
		if _, err := g.handle(t.Context(), conn, "1000", request{Operation: "names", Names: bad}); err == nil {
			t.Errorf("%s was published", label)
		}
	}
	if _, err := g.handle(t.Context(), conn, "1000", request{Operation: "names", Names: map[string]string{name: "127.100.128.5", short: "127.100.128.5"}}); err != nil {
		t.Fatal(err)
	}
	delete(g.leases, "a")
	if g.removeUnservedNames(conn); len(g.names[conn]) != 0 {
		t.Errorf("names %v outlive the service", g.names[conn])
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
	g.leases["service"] = &guardedLease{hostname: name, ip: "127.100.130.7", port: 22, owner: conn, uid: "1000"}
	if err := g.replaceAliases(t.Context(), conn, "1000", map[string]string{name: splitdns.BrowserGatewayHostname}); err != nil {
		t.Fatalf("the service alias: %v", err)
	}
	if !g.leafAuthorized(conn, "1000", leafRequest{local: name, domain: testBrowserDomain, alias: "home"}) {
		t.Fatal("the service alias does not authorize its certificate")
	}
	if base, port, ok := splitdns.ParseServicePortHostname("8123."+name, testBrowserDomain); !ok || base != name || port != 8123 {
		t.Fatalf("service port host: %q %d %v", base, port, ok)
	}
	if g.leafAuthorized(conn, "1000", leafRequest{local: "cam.home." + testBrowserDomain, domain: testBrowserDomain, alias: "home"}) {
		t.Fatal("a name that is no alias was authorized")
	}
	if err := g.replaceAliases(t.Context(), conn, "1000", map[string]string{name: "other.home." + testBrowserDomain}); err == nil {
		t.Fatal("a named alias with a non-gateway, non-numeric target was accepted")
	}
}
