//go:build linux

package mobile

import (
	"crypto/x509"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/privatedomain"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// Every domain the server lists names the machines on this device: answered here, the first one shown, all under the one certificate
// the user installs. A name with a public record of its own stays the website's, and the domains go with the workspace.
func TestEveryDomainNamesTheMachines(t *testing.T) {
	c, _, ws := workspaceCore(t)
	ws.mu.Lock()
	ws.private = []string{"home.example.org", "short.example"}
	ws.mu.Unlock()
	listed := call(t, c, "machines.list", "{}")
	machine := listed["machines"].([]any)[0].(map[string]any)
	service := machine["services"].([]any)[0].(map[string]any)
	if listed["localDomain"] != "home.example.org" || machine["dnsName"] != "mac.home.example.org" || service["host"] != "8000.mac.home.example.org" {
		t.Fatalf("shown names: %v %v %v", listed["localDomain"], machine["dnsName"], service["host"])
	}
	for name, want := range map[string]string{"mac.home.example.org.": "100.127.1.7", "8000.mac.home.example.org.": "100.127.0.1", "mac.example.test.": "100.127.1.7", "mac.short.example.": "100.127.1.7"} {
		if addr, code := resolveName(t, c, name); addr != want {
			t.Errorf("%s = %q (%v), want %q", name, addr, code, want)
		}
	}
	for _, name := range []string{"home.example.org.", "www.home.example.org.", "nobody.home.example.org."} {
		if addr, code := resolveName(t, c, name); addr != splitdns.BrowserGatewayIP {
			t.Errorf("%s = %q (%v), want it left to the network's DNS", name, addr, code)
		}
	}
	if g := (&gateway{core: c}); !g.isMachineName("mch_p", "mac.home.example.org") || g.isMachineName("mch_p", "www.home.example.org") {
		t.Error("the machine's own https name under the domain")
	}
	if got := call(t, c, "core.state", "{}")["localDomains"].([]any); !slices.Equal(got, []any{"mac.home.example.org", "mac.short.example", "example.test"}) {
		t.Errorf("localDomains = %v", got)
	}
	raw, err := c.CACertificatePEM()
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(raw)) {
		t.Fatal("no certificate to install")
	}
	g, _ := testGateway(t, c)
	for _, name := range []string{"mac.example.test", "example.test", "mac.home.example.org", "8000.mac.home.example.org", "mac.short.example"} {
		leaf, err := g.issueCertificate(t.Context(), name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := leaf.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: name}); err != nil {
			t.Errorf("the one installed certificate does not cover %s: %v", name, err)
		}
	}
	// The root has no name limit: whatever else is asked for gets nothing.
	for _, name := range []string{"", "example.org", "home.example.org", "www.home.example.org", "nobody.home.example.org", "short.example", "bank.example.net", "mac.home.example.org.bank.example.net", "*.home.example.org", "org"} {
		if _, err := g.issueCertificate(t.Context(), name); err == nil {
			t.Errorf("the phone signed a certificate for %q", name)
		}
	}
	call(t, c, "workspace.set", `{"id":"ws3"}`)
	if addr, _ := resolveName(t, c, "mac.home.example.org."); addr != splitdns.BrowserGatewayIP {
		t.Errorf("another workspace still answers under the domain: %q", addr)
	}
	call(t, c, "workspace.set", `{"id":"personal"}`)
	ws.mu.Lock()
	ws.private = []string{"short.example"}
	ws.mu.Unlock()
	call(t, c, "machines.list", "{}")
	if addr, _ := resolveName(t, c, "mac.home.example.org."); addr != splitdns.BrowserGatewayIP {
		t.Errorf("a removed domain still answers: %q", addr)
	}
	if addr, _ := resolveName(t, c, "mac.short.example."); addr != "100.127.1.7" {
		t.Errorf("the domain that stays: %q", addr)
	}
	if _, err := g.issueCertificate(t.Context(), "mac.home.example.org"); err == nil {
		t.Error("the phone signed a certificate under a removed domain")
	}
	if again, err := c.CACertificatePEM(); err != nil || again != raw {
		t.Errorf("other domains made another certificate to install: %v", err)
	}
}

// A host that only the company's own DNS knows keeps its name when a machine has the same one. Another network is asked again.
func TestAnInternalNameStaysTheNetworks(t *testing.T) {
	c, _, ws := workspaceCore(t)
	ws.mu.Lock()
	ws.private = []string{"home.example.org"}
	ws.mu.Unlock()
	g, _ := testGateway(t, c)
	const name = "mac.home.example.org"
	call(t, c, "machines.list", "{}")
	if addr, _ := resolveName(t, c, name+"."); addr != "100.127.1.7" {
		t.Fatalf("on a network without such a host = %q", addr)
	}
	c.NetworkChanged("192.0.2.1", "", "wlan0", 100)
	first := c.names
	if c.NetworkChanged("192.0.2.1", "", "wlan0", 100); c.names != first {
		t.Error("the same network again forgot its answers")
	}
	if c.NetworkChanged("192.0.2.1", "", "wlan0", 200); c.names == first {
		t.Error("another network with its DNS at the same address kept the last one's answers")
	}
	networkDNS(t, c, name) // that network's server
	call(t, c, "machines.list", "{}")
	if addr, _ := resolveName(t, c, name+"."); addr != "10.0.0.5" {
		t.Errorf("the company's host = %q, want its own address", addr)
	}
	if _, err := g.issueCertificate(t.Context(), name); err == nil {
		t.Error("the phone signed a certificate for the company's host")
	}
	if addr, _ := resolveName(t, c, "mac.example.test."); addr != "100.127.1.7" {
		t.Errorf("under the server's domain = %q", addr)
	}
}

// An answer from the network's second DNS server, the first being silent, counts only until the next check.
func TestASecondDNSServersAnswerIsAskedForAgain(t *testing.T) {
	c, _, ws := workspaceCore(t)
	ws.mu.Lock()
	ws.private = []string{"home.example.org"}
	ws.mu.Unlock()
	const name = "mac.home.example.org"
	c.mu.Lock()
	c.dns = append([]string{"127.0.0.1:1"}, c.dns...) // nothing answers there
	c.mu.Unlock()
	call(t, c, "machines.list", "{}")
	if addr, _ := resolveName(t, c, name+"."); addr != "100.127.1.7" {
		t.Fatalf("with the second server's answer = %q", addr)
	}
	networkDNS(t, c, name) // the first one answers again
	call(t, c, "machines.list", "{}")
	if addr, _ := resolveName(t, c, name+"."); addr != "10.0.0.5" {
		t.Errorf("the company's host = %q, want its own address", addr)
	}
}

// On another network the last one's answers do not stand when the new check fails; the server's own domain has machines only.
func TestANetworkThatCannotBeAskedKeepsOnlyTheServersDomain(t *testing.T) {
	c, _, ws := workspaceCore(t)
	ws.mu.Lock()
	ws.private = []string{"home.example.org"}
	ws.mu.Unlock()
	call(t, c, "machines.list", "{}")
	workspaceVPN(t, c)
	named := func() bool { return c.inventory.endings().DomainOf("mac.home.example.org") != "" }
	if !named() {
		t.Fatal("no name under the other domain")
	}
	ws.mu.Lock()
	ws.failLists = true
	ws.mu.Unlock()
	c.NetworkChanged("fe80::1%5", "", "wlan0", 100)
	if got := c.upstreamDNS(); !slices.Equal(got, []string{"[fe80::1%5]:53"}) {
		t.Errorf("the link-local DNS server = %v, want its zone kept", got)
	}
	for end := time.Now().Add(10 * time.Second); named(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the last network's name stands")
		}
	}
	if addr, _ := resolveName(t, c, "mac.example.test."); addr != "100.127.1.7" {
		t.Errorf("under the server's domain = %q", addr)
	}
}

// A server the person chose may use the default domain this app was built with; any other foreign one gets no names and is reported.
func TestAChosenServerUsesTheDefaultDomainOnly(t *testing.T) {
	built := buildinfo.DefaultLocalAccessDomain
	t.Cleanup(func() { buildinfo.DefaultLocalAccessDomain = built })
	buildinfo.DefaultLocalAccessDomain = "boats.example.org"
	for domain, allowed := range map[string]bool{"boats.example.org": true, "boats.example.net": false, "sub.boats.example.org": false} {
		c, _, ws := workspaceCore(t)
		c.customServer = true // api.example.test
		if err := os.Remove(c.domainFile()); err != nil {
			t.Fatal(err)
		}
		ws.mu.Lock()
		ws.domain = domain
		ws.mu.Unlock()
		listed := call(t, c, "machines.list", "{}")
		addr, _ := resolveName(t, c, "mac."+domain+".")
		g, _ := testGateway(t, c)
		_, err := g.issueCertificate(t.Context(), "mac."+domain)
		if allowed && (listed["localDomain"] != domain || listed["refusedDomain"] != nil || addr != "100.127.1.7" || err != nil) {
			t.Errorf("%s: %v, %q, %v; want names and a certificate", domain, listed, addr, err)
		}
		if !allowed && (listed["localDomain"] != nil || listed["refusedDomain"] != domain || addr == "100.127.1.7" || err == nil) {
			t.Errorf("%s: %v, %q, %v; want it refused and reported", domain, listed, addr, err)
		}
	}
}

// A server's word alone never gives it another site's names, not even under its own domain: public DNS has to agree, as on computers.
func TestAServerCannotNameAnotherSitesDomain(t *testing.T) {
	c, _, ws := workspaceCore(t) // its server answers yes about every name
	g, _ := testGateway(t, c)
	use := func(domain string) (refused any, answered, signed bool) {
		ws.mu.Lock()
		ws.private = []string{domain}
		ws.mu.Unlock()
		refused = call(t, c, "machines.list", "{}")["refusedDomain"]
		addr, _ := resolveName(t, c, "mac."+domain+".")
		_, err := g.issueCertificate(t.Context(), "mac."+domain)
		return refused, addr == "100.127.1.7", err == nil
	}
	for _, domain := range []string{"bank.example.net", "sub.example.test", "org"} {
		if refused, answered, signed := use(domain); refused != domain || answered || signed && domain != "sub.example.test" { // the server's own domain is its to sign
			t.Errorf("%s: refused %v, answered %v, signed %v", domain, refused, answered, signed)
		}
	}
	if refused, answered, signed := use("home.example.org"); refused != nil || !answered || !signed {
		t.Errorf("a proven domain: refused %v, answered %v, signed %v", refused, answered, signed)
	}
	// Without the public resolvers nothing is proven; another network is asked at once.
	reachable := privatedomain.Resolvers
	privatedomain.Resolvers = []string{reachable[0], "http://127.0.0.1:1"}
	if refused, answered, signed := use("short.example"); refused != "short.example" || answered || signed {
		t.Errorf("unreachable resolver: refused %v, answered %v, signed %v", refused, answered, signed)
	}
	privatedomain.Resolvers = reachable
	c.NetworkChanged("192.0.2.1", "", "wlan0", 100)
	networkDNS(t, c)
	if refused, answered, _ := use("short.example"); refused != nil || !answered {
		t.Errorf("on another network: refused %v, answered %v", refused, answered)
	}
}
