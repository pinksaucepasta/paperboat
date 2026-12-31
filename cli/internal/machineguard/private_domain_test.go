//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/privatedomain"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// proveAs replaces the checks. asked records what they were asked.
func proveAs(t *testing.T, domain, name func(string) (bool, error)) (asked *[]string) {
	t.Helper()
	asked = new([]string)
	previousDomain, previousName := provePrivateDomain, provePrivateName
	t.Cleanup(func() { provePrivateDomain, provePrivateName = previousDomain, previousName })
	provePrivateDomain = func(_ context.Context, _, value string) (bool, error) { return domain(value) }
	provePrivateName = func(_ context.Context, _, value string) (bool, error) {
		*asked = append(*asked, value)
		return name(value)
	}
	return asked
}

func awaitPrivateState(t *testing.T, g *guardServer, owner, domain, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := g.runtimeStatus(owner).PrivateDomains[domain]
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s is %q, want %q", domain, got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func yes(string) (bool, error) { return true, nil }

// privateGuard serves laptop (port 3000 and the service grafana) for owner, and holds home.example.com for it.
func privateGuard(t *testing.T) (*guardServer, *certificateConnection, string) {
	t.Helper()
	owner, _ := testOwners()
	ca, err := splitdns.LoadOrCreateRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	conn := &certificateConnection{identity: owner}
	g := &guardServer{cfg: Config{StateDir: testStateDir(t)}, ca: ca, trustReady: true, connections: map[controlConn]string{conn: owner},
		aliases: map[controlConn]map[string]string{conn: {"3000.laptop." + testBrowserDomain: splitdns.BrowserGatewayHostname, "grafana.laptop." + testBrowserDomain: splitdns.BrowserGatewayHostname}},
		leases:  map[string]*guardedLease{"gateway": {hostname: splitdns.BrowserGatewayHostname, ip: splitdns.BrowserGatewayIP, port: 443, uid: owner, owner: conn}}}
	if err := g.setPrivateDomains(t.Context(), owner, []string{"home.example.com"}); err != nil {
		t.Fatal(err)
	}
	return g, conn, owner
}

func leafOf(t *testing.T, bundle *CertificateBundle) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode(bundle.CertificatePEM)
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return leaf
}

func TestPrivateDomainSignsOnlyThisUsersProvenMachineNames(t *testing.T) {
	asked := proveAs(t, yes, func(name string) (bool, error) { return name == "laptop.home.example.com", nil })
	g, conn, owner := privateGuard(t)
	awaitPrivateState(t, g, owner, "home.example.com", PrivateDomainReady)

	for host, want := range map[string][]string{
		"laptop.home.example.com":              {"laptop.home.example.com", "*.laptop.home.example.com"},
		"3000.laptop.home.example.com":         {"laptop.home.example.com", "*.laptop.home.example.com"},
		"8080.grafana.laptop.home.example.com": {"laptop.home.example.com", "*.laptop.home.example.com", "*.grafana.laptop.home.example.com"},
		"laptop." + testBrowserDomain:          {"*." + testBrowserDomain, "*.laptop." + testBrowserDomain},
	} {
		bundle, err := g.certificate(t.Context(), conn, owner, host)
		if err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		leaf := leafOf(t, bundle)
		if !slices.Equal(leaf.DNSNames, want) {
			t.Errorf("%s names %v, want %v", host, leaf.DNSNames, want)
		}
		if time.Until(leaf.NotAfter) > 48*time.Hour {
			t.Errorf("%s lives until %s", host, leaf.NotAfter)
		}
	}
	if !slices.Equal(*asked, []string{"laptop.home.example.com"}) {
		t.Errorf("asked about %v, want the machine once", *asked)
	}
	for _, host := range []string{"home.example.com", "*.home.example.com", "www.home.example.com", "desktop.home.example.com", "4000.laptop.home.example.com", "laptop.example.com", "laptop.other.example.com", "laptop.home.example.com.evil.example"} {
		if _, err := g.certificate(t.Context(), conn, owner, host); err == nil {
			t.Errorf("signed %s", host)
		}
	}
	if len(*asked) != 1 {
		t.Errorf("asked about names this connection does not serve: %v", *asked)
	}

	// Another OS user holds nothing of this one's.
	_, other := testOwners()
	otherConn := &certificateConnection{identity: other}
	g.connections[otherConn] = other
	g.aliases[otherConn] = map[string]string{"3000.laptop." + testBrowserDomain: splitdns.BrowserGatewayHostname}
	g.leases["other"] = &guardedLease{hostname: splitdns.BrowserGatewayHostname, ip: splitdns.BrowserGatewayIP, port: 443, uid: other, owner: otherConn}
	if _, err := g.certificate(t.Context(), otherConn, other, "laptop.home.example.com"); err == nil {
		t.Error("another OS user used this one's domain")
	}
	if states := g.runtimeStatus(other).PrivateDomains; len(states) != 0 {
		t.Errorf("another OS user sees %v", states)
	}

	// Removed from the workspace: the name stops at once, and the local access domain keeps working.
	if err := g.setPrivateDomains(t.Context(), owner, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := g.certificate(t.Context(), conn, owner, "laptop.home.example.com"); err == nil {
		t.Error("signed under a removed domain")
	}
	if _, err := g.certificate(t.Context(), conn, owner, "laptop."+testBrowserDomain); err != nil {
		t.Error(err)
	}
}

// A machine that shares its name with a website of the domain (www, auth) is never signed for.
func TestPrivateMachineNameWithItsOwnRecordIsRefused(t *testing.T) {
	proveAs(t, yes, func(string) (bool, error) { return false, nil })
	g, conn, owner := privateGuard(t)
	awaitPrivateState(t, g, owner, "home.example.com", PrivateDomainReady)
	if _, err := g.certificate(t.Context(), conn, owner, "laptop.home.example.com"); !errors.Is(err, errPrivateNameElsewhere) {
		t.Fatalf("refusal = %v", err)
	}
	if len(g.certificates[conn]) != 0 {
		t.Fatal("a refused name was signed")
	}
}

func TestPrivateDomainIsNotUsedUntilProven(t *testing.T) {
	unreachable := errors.New("no route to the resolver")
	for want, answer := range map[string]func(string) (bool, error){
		PrivateDomainRefused: func(string) (bool, error) { return false, nil },
		PrivateDomainBlocked: func(string) (bool, error) { return false, unreachable },
	} {
		asked := proveAs(t, answer, yes)
		g, conn, owner := privateGuard(t)
		awaitPrivateState(t, g, owner, "home.example.com", want)
		if _, err := g.certificate(t.Context(), conn, owner, "laptop.home.example.com"); err == nil || len(*asked) != 0 {
			t.Errorf("%s: signed, or asked about %v", want, *asked)
		}
	}
}

func TestPrivateDomainsAreBounded(t *testing.T) {
	proveAs(t, yes, yes)
	owner, _ := testOwners()
	g := &guardServer{cfg: Config{StateDir: testStateDir(t)}}
	for name, domains := range map[string][]string{
		"public suffix":             {"co.uk"},
		"hosting suffix":            {"github.io"},
		"wildcard":                  {"*.example.com"},
		"upper case":                {"Home.example.com"},
		"the local domain":          {testBrowserDomain},
		"under the local domain":    {"x." + testBrowserDomain},
		"above the local domain":    {"example.test"},
		"twice":                     {"home.example.com", "home.example.com"},
		"one under another":         {"example.com", "home.example.com"},
		"one above another":         {"home.example.com", "example.com"},
		"more than a user may hold": {"a1.example", "a2.example", "a3.example", "a4.example", "a5.example", "a6.example", "a7.example", "a8.example", "a9.example"},
	} {
		if err := g.setPrivateDomains(t.Context(), owner, domains); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if states := g.runtimeStatus(owner).PrivateDomains; len(states) != 0 {
		t.Errorf("a refused list was kept: %v", states)
	}
}

// A guard that restarts on a network where the resolvers are blocked still serves what it had proven.
func TestProvenPrivateDomainSurvivesARestart(t *testing.T) {
	proveAs(t, yes, yes)
	g, _, owner := privateGuard(t)
	awaitPrivateState(t, g, owner, "home.example.com", PrivateDomainReady)
	awaitStored := time.Now().Add(5 * time.Second)
	for {
		domains, err := loadBrowserDomains(g.cfg.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if proof := domains.Private[owner]["home.example.com"]; proof != nil && !proof.Verified.IsZero() {
			restarted := &guardServer{cfg: g.cfg, private: privateDomains{held: domains.Private}}
			if restarted.private.covering(owner, "laptop.home.example.com") != "home.example.com" {
				t.Fatal("the stored proof is not used")
			}
			return
		}
		if time.Now().After(awaitStored) {
			t.Fatalf("the proof was not stored: %+v", domains)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestPrivateProofLifetime(t *testing.T) {
	start := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	at := func(hours float64) time.Time { return start.Add(time.Duration(hours * float64(time.Hour))) }
	offline := errors.New("offline")
	var p privateProof
	if !p.Due(start, privatedomain.Retry) || p.State() != PrivateDomainChecking {
		t.Fatal("a new domain is not checked at once")
	}
	p.Record(true, nil, start, privatedomain.Grace)
	if p.Due(at(11), privatedomain.Retry) || !p.Due(at(12), privatedomain.Retry) {
		t.Fatal("a proof is not made again after 12 hours")
	}
	p.Record(false, offline, at(12), privatedomain.Grace)
	p.Record(false, offline, at(60), privatedomain.Grace)
	if p.State() != PrivateDomainReady || p.Due(at(60), privatedomain.Retry) || !p.Due(at(60.1), privatedomain.Retry) {
		t.Fatal("no answer must keep the last one and be asked again soon")
	}
	p.Record(false, nil, at(61), privatedomain.Grace)
	if p.State() != PrivateDomainReady {
		t.Fatal("one refusal took the names away")
	}
	p.Record(true, nil, at(73), privatedomain.Grace)
	p.Record(false, nil, at(85), privatedomain.Grace)
	p.Record(false, nil, at(97), privatedomain.Grace)
	if p.State() != PrivateDomainReady {
		t.Fatal("two refusals 12 hours apart took the names away")
	}
	p.Record(false, nil, at(109), privatedomain.Grace)
	if p.State() != PrivateDomainRefused {
		t.Fatal("refused for a day and still used")
	}
	p.Record(true, nil, at(110), privatedomain.Grace)
	if p.State() != PrivateDomainReady {
		t.Fatal("not used again once proven")
	}
	p.Record(false, nil, at(122), 0)
	if p.State() != PrivateDomainRefused {
		t.Fatal("a machine name with a record of its own is still signed")
	}
}

// A list that cannot be stored changes nothing, and names are proven again once the list changed.
func TestPrivateDomainListIsAllOrNothing(t *testing.T) {
	asked := proveAs(t, yes, yes)
	g, conn, owner := privateGuard(t)
	awaitPrivateState(t, g, owner, "home.example.com", PrivateDomainReady)
	sign := func() {
		t.Helper()
		if _, err := g.certificate(t.Context(), conn, owner, "laptop.home.example.com"); err != nil {
			t.Fatal(err)
		}
	}
	sign()
	g.private.mu.Lock()
	for user := range 60 { // more than the state file may hold
		held := map[string]*privateProof{}
		for i := range MaxPrivateDomains {
			held[strings.Repeat("a", 200)+strconv.Itoa(i)] = &privateProof{}
		}
		g.private.held["filler-"+strconv.Itoa(user)] = held
	}
	g.private.mu.Unlock()
	if err := g.setPrivateDomains(t.Context(), owner, []string{"other.example.com"}); err == nil || g.private.covering(owner, "laptop.home.example.com") == "" {
		t.Fatalf("a list that could not be stored changed what is held: %v", err)
	}
	g.private.mu.Lock()
	maps.DeleteFunc(g.private.held, func(user string, _ map[string]*privateProof) bool { return user != owner })
	g.private.mu.Unlock()
	for _, domains := range [][]string{nil, {"home.example.com"}} {
		if err := g.setPrivateDomains(t.Context(), owner, domains); err != nil {
			t.Fatal(err)
		}
	}
	awaitPrivateState(t, g, owner, "home.example.com", PrivateDomainReady)
	clear(g.certificates)
	sign()
	if len(*asked) != 2 {
		t.Fatalf("names asked about: %v, want the name once per list", *asked)
	}
}

// The request a daemon sends stays decodable by the guard's strict reader.
func TestPrivateDomainsRequestShape(t *testing.T) {
	data, err := json.Marshal(request{Operation: "private_domains", Domains: []string{"home.example.com"}})
	if err != nil || string(data) != `{"operation":"private_domains","domains":["home.example.com"]}` {
		t.Fatalf("%s, %v", data, err)
	}
}
