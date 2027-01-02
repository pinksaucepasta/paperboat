package installation

import (
	"strings"
	"testing"
)

func TestPartsDomainIsTheAPIHostsDomain(t *testing.T) {
	for host, want := range map[string]string{
		"api.example.com":      "example.com",
		"API.example.com.":     "example.com",
		"api.example.co.uk":    "example.co.uk",
		"deep.api.example.io":  "api.example.io",
		"api.boat.example.net": "boat.example.net",
		"example.co.uk":        "boat.example.net", // what is above it is the suffix co.uk
		"x.vercel.app":         "boat.example.net", // likewise
		"example.com":          "boat.example.net",
		"localhost":            "boat.example.net",
		"192.0.2.1":            "boat.example.net",
		"":                     "boat.example.net",
	} {
		if got := PartsDomain(host, "boat.example.net"); got != want {
			t.Errorf("%q: %q, want %q", host, got, want)
		}
	}
}

func TestCheckNamesNamesBothSettings(t *testing.T) {
	domains := map[string]string{TunnelDomain: "tunnel.example.com", RuntimeDomain: "runtime.example.com", LocalAccessDomain: ""}
	good := map[string]string{APIAddress: "api.example.com", ConsoleOrigin: "app.example.org", StorageHost: "", TrackerHost: "", AdminOrigin: "my-tunnel.example.com"}
	if err := CheckNames("example.com", good, domains); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		setting, host, other string
	}{
		"two parts":          {AdminOrigin, "app.example.org", ConsoleOrigin},
		"in the tunnels":     {AdminOrigin, "panel.tunnel.example.com", TunnelDomain},
		"the runtime domain": {StorageHost, "runtime.example.com", RuntimeDomain},
		"the API at the top": {APIAddress, "tunnel.example.com", TunnelDomain},
	} {
		parts := map[string]string{APIAddress: "api.example.com", ConsoleOrigin: "app.example.org"}
		parts[c.setting] = c.host
		if err := CheckNames("example.com", parts, domains); err == nil || !strings.Contains(err.Error(), c.setting) || !strings.Contains(err.Error(), c.other) || !strings.Contains(err.Error(), c.host) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The names of nodes go beside the API, or under PAPERBOAT_DOMAIN when nothing is beside it; no tunnel may be named there.
func TestCheckNamesKeepsTheNodesDomainFree(t *testing.T) {
	parts := map[string]string{APIAddress: "example.org", ConsoleOrigin: "app.example.net"}
	if err := CheckNames("example.com", parts, map[string]string{TunnelDomain: "example.com"}); err == nil || !strings.Contains(err.Error(), TunnelDomain) {
		t.Errorf("tunnels where the nodes are: %v", err)
	}
	parts[APIAddress] = "api.example.org"
	if err := CheckNames("example.com", parts, map[string]string{TunnelDomain: "example.com"}); err != nil {
		t.Errorf("the API has a domain beside it: %v", err)
	}
}
