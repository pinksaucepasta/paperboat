//go:build linux

package mobile

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"slices"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// The selected workspace's own domain names its machines on this device: answered here, shown first, with a certificate of its
// own; a name there with a public record of its own stays the website's, and the domain goes with the workspace.
func TestTheWorkspacesOwnDomainNamesItsMachines(t *testing.T) {
	c, _, ws := workspaceCore(t)
	ws.mu.Lock()
	ws.private = "home.example.org"
	ws.mu.Unlock()
	listed := call(t, c, "machines.list", "{}")
	machine := listed["machines"].([]any)[0].(map[string]any)
	service := machine["services"].([]any)[0].(map[string]any)
	if listed["localDomain"] != "home.example.org" || machine["dnsName"] != "mac.home.example.org" || service["host"] != "8000.mac.home.example.org" {
		t.Fatalf("shown names: %v %v %v", listed["localDomain"], machine["dnsName"], service["host"])
	}
	for name, want := range map[string]string{"mac.home.example.org.": "100.127.1.7", "8000.mac.home.example.org.": "100.127.0.1", "mac.example.test.": "100.127.1.7"} {
		if addr, code := resolveName(t, c, name); addr != want {
			t.Errorf("%s = %q (%v), want %q", name, addr, code, want)
		}
	}
	for _, name := range []string{"home.example.org.", "www.home.example.org.", "nobody.home.example.org."} {
		if addr, code := resolveName(t, c, name); addr != "" || code != dnsmessage.RCodeServerFailure { // no upstream in a test
			t.Errorf("%s = %q (%v), want it left to the network's DNS", name, addr, code)
		}
	}
	if g := (&gateway{core: c}); !g.isMachineName("mch_p", "mac.home.example.org") || g.isMachineName("mch_p", "www.home.example.org") {
		t.Error("the machine's own https name under the domain")
	}
	if got := call(t, c, "core.state", "{}")["localDomains"].([]any); !slices.Equal(got, []any{"example.test", "mac.home.example.org"}) {
		t.Errorf("localDomains = %v", got)
	}
	raw, err := c.CACertificatePEM()
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode([]byte(raw))
	if root, err := x509.ParseCertificate(block.Bytes); err != nil || !root.PermittedDNSDomainsCritical || len(root.PermittedDNSDomains) != 1 || root.PermittedDNSDomains[0] != "home.example.org" {
		t.Fatalf("the certificate to install must be limited to the domain: %v %v", root.PermittedDNSDomains, err)
	}
	call(t, c, "workspace.set", `{"id":"ws3"}`)
	if addr, _ := resolveName(t, c, "mac.home.example.org."); addr != "" {
		t.Errorf("another workspace still answers under the domain: %q", addr)
	}
	call(t, c, "workspace.set", `{"id":"personal"}`)
	ws.mu.Lock()
	ws.private = ""
	ws.mu.Unlock()
	call(t, c, "machines.list", "{}")
	if addr, _ := resolveName(t, c, "mac.home.example.org."); addr != "" {
		t.Errorf("a removed domain still answers: %q", addr)
	}
}

func TestOwnNamesLeaveOutAWebsiteOfTheSameName(t *testing.T) {
	c, _, ws := workspaceCore(t)
	s, err := c.currentSession()
	if err != nil {
		t.Fatal(err)
	}
	client, err := c.unscopedClient(s)
	if err != nil {
		t.Fatal(err)
	}
	machines := []api.UserMachine{{ID: "1", Alias: "Mac"}, {ID: "2", Alias: "www"}}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for range 2 {
		if names := c.ownNames(ctx, client, "home.example.org", machines); !slices.Equal(names, []string{"mac"}) {
			t.Fatalf("own names %q", names)
		}
	}
	asked := 0
	for _, u := range ws.seen() {
		if u.Path == "/v1/private-names/mac.home.example.org" || u.Path == "/v1/private-names/www.home.example.org" {
			asked++
		}
	}
	if asked != 2 {
		t.Errorf("asked %d times, want each name once", asked)
	}
}
