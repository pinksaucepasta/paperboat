//go:build linux || darwin || windows

package machineguard

import (
	"encoding/json"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

func TestProtectedBrowserDomainSelectionValidation(t *testing.T) {
	owner, _ := testOwners()
	for _, domain := range []string{"com", "co.uk", "github.io", "*.mynet.xyz", "Mynet.xyz"} {
		data, _ := json.Marshal(browserDomains{Schema: browserDomainSchema, Private: map[string]map[string]*privateProof{owner: {domain: {}}}})
		if _, err := decodeBrowserDomains(data); err == nil {
			t.Fatalf("accepted unsafe protected domain %q", domain)
		}
	}
	for _, data := range []string{`{}`, `{"schema":"other"}`, `{"schema":"paperboat.browser-domains/v1","private":{"foreign owner":{"mynet.xyz":{}}}}`, `{"schema":"paperboat.browser-domains/v1","private":{"` + owner + `":{"mynet.xyz":null}}}`, `{"schema":"paperboat.browser-domains/v1","default":"com"}`} {
		if _, err := decodeBrowserDomains([]byte(data)); err == nil {
			t.Fatalf("accepted malformed selection %s", data)
		}
	}
	data, _ := json.Marshal(browserDomains{Schema: browserDomainSchema, Private: map[string]map[string]*privateProof{owner: {"mynet.xyz": {}}}})
	if got, err := decodeBrowserDomains(data); err != nil || got.Private[owner]["mynet.xyz"] == nil {
		t.Fatalf("valid selection: %+v %v", got, err)
	}
}
func TestNamedBrowserAliasesRequireExactNumericTarget(t *testing.T) {
	domain := "mynet.xyz"
	numeric := "8989.laptop." + domain
	named := "jellyfin.laptop." + domain
	aliases := map[string]string{numeric: splitdns.BrowserGatewayHostname, named: numeric}
	if got := browserAliasTarget(aliases, named, domain); got != numeric {
		t.Fatal("named route did not resolve its numeric registration")
	}
	aliases[named] = splitdns.BrowserGatewayHostname // a published LAN service
	if got := browserAliasTarget(aliases, named, domain); got != named {
		t.Fatalf("a published service's name resolved to %q", got)
	}
	for _, target := range []string{"gateway." + domain, "3000.laptop." + domain, "8989.other." + domain, "8989.laptop.local.example.test", named, "second.laptop." + domain} {
		aliases[named] = target
		aliases["second.laptop."+domain] = numeric
		if browserAliasTarget(aliases, named, domain) != "" {
			t.Fatalf("accepted invalid target %q", target)
		}
	}
	aliases[named] = numeric
	delete(aliases, numeric)
	if browserAliasTarget(aliases, named, domain) != "" {
		t.Fatal("named route survived numeric withdrawal")
	}
}

// A top-level name (<name>.<domain>) targets one exact numeric registration of any machine, never a chain.
func TestTopLevelBrowserNameRequiresExactNumericTarget(t *testing.T) {
	domain := "mynet.xyz"
	numeric := "8096.media." + domain
	top := "jellyfin." + domain
	aliases := map[string]string{numeric: splitdns.BrowserGatewayHostname, top: numeric}
	if got := browserAliasTarget(aliases, top, domain); got != numeric {
		t.Fatalf("top-level name resolved to %q", got)
	}
	aliases[top] = splitdns.BrowserGatewayHostname // a published LAN device
	if got := browserAliasTarget(aliases, top, domain); got != top {
		t.Fatalf("a published device's name resolved to %q", got)
	}
	for _, target := range []string{"app.media." + domain, "3000.media." + domain, "gateway." + domain, ""} {
		aliases[top] = target
		aliases["app.media."+domain] = numeric
		if browserAliasTarget(aliases, top, domain) != "" {
			t.Fatalf("accepted invalid top-level target %q", target)
		}
	}
	aliases = map[string]string{numeric: splitdns.BrowserGatewayHostname, "gateway." + domain: numeric}
	if browserAliasTarget(aliases, "gateway."+domain, domain) != "" {
		t.Fatal("accepted the reserved gateway label as a top-level name")
	}
}
