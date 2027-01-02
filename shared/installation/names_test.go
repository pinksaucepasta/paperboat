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
	if err := CheckNames(good, domains); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		setting, host, other string
	}{
		"two parts":          {AdminOrigin, "app.example.org", ConsoleOrigin},
		"in the tunnels":     {AdminOrigin, "panel.tunnel.example.com", TunnelDomain},
		"the runtime domain": {StorageHost, "runtime.example.com", RuntimeDomain},
	} {
		parts := map[string]string{APIAddress: "api.example.com", ConsoleOrigin: "app.example.org"}
		parts[c.setting] = c.host
		if err := CheckNames(parts, domains); err == nil || !strings.Contains(err.Error(), c.setting) || !strings.Contains(err.Error(), c.other) || !strings.Contains(err.Error(), c.host) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
