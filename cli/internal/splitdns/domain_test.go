package splitdns

import "testing"

func TestBrowserDomainRejectsBroadAndInvalidTrust(t *testing.T) {
	for _, domain := range []string{"com", "co.uk", "github.io", "localhost", "*.mynet.xyz", "https://mynet.xyz", "127.0.0.1", "mynet.xyz:443", "mynet.xyz.", "my_net.xyz", "éxample.com"} {
		if _, err := NormalizeBrowserDomain(domain); err == nil {
			t.Fatalf("unsafe domain accepted: %s", domain)
		}
	}
	for _, domain := range []string{testBrowserDomain, "mynet.xyz", "private.example.co.uk"} {
		if got, err := NormalizeBrowserDomain(domain); err != nil || got != domain {
			t.Fatalf("valid domain %s rejected: %q %v", domain, got, err)
		}
	}
}
func TestParseBrowserHostname(t *testing.T) {
	for _, tc := range []struct{ host, machine, label string }{{"laptop.mynet.xyz", "laptop", ""}, {"3000.laptop.mynet.xyz", "laptop", "3000"}, {"jellyfin.laptop.mynet.xyz", "laptop", "jellyfin"},
		{"coolify.nas.laptop.mynet.xyz", "laptop", "coolify.nas"}} {
		m, l, err := ParseBrowserHostname(tc.host, "mynet.xyz")
		if err != nil || m != tc.machine || l != tc.label {
			t.Fatalf("%s: %s %s %v", tc.host, m, l, err)
		}
	}
	for _, host := range []string{"mynet.xyz", "LAPTOP.mynet.xyz", "w.x.y.laptop.mynet.xyz", "8000.y.laptop.mynet.xyz", "x.22.laptop.mynet.xyz", "0001.laptop.mynet.xyz", "65536.laptop.mynet.xyz", "laptop.mynet.xyz.other", "*.laptop.mynet.xyz"} {
		if _, _, err := ParseBrowserHostname(host, "mynet.xyz"); err == nil {
			t.Fatalf("invalid hostname accepted: %s", host)
		}
	}
}

func TestBrowserDomainHasNoBuiltInDefault(t *testing.T) {
	for _, empty := range []string{"", "  "} {
		if domain, err := NormalizeBrowserDomain(empty); err == nil {
			t.Fatalf("empty domain %q normalized to %q; the domain must come from the deployment", empty, domain)
		}
	}
}
