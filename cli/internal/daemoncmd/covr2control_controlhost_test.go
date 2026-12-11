package daemoncmd

import "testing"

// controlHost feeds controlbackoff.Transport.Host, whose contract is "host with port; empty tracks every
// host" on the shared transport. A parse that drops the port fans backoff out per-host wrongly, and one
// that keeps userinfo or the raw string on error keys on something no request URL ever carries.
func TestCovR2ControlControlHost(t *testing.T) {
	for _, test := range []struct {
		name string
		in   string
		want string
	}{
		{"host and port", "https://api.example.test:8443/v1", "api.example.test:8443"},
		{"host without port", "https://api.example.test/v1", "api.example.test"},
		{"userinfo stripped", "https://user:secret@api.example.test:8443/v1", "api.example.test:8443"},
		{"ipv6 host and port", "https://[2001:db8::1]:8443/v1", "[2001:db8::1]:8443"},
		{"empty", "", ""},
		{"relative path has no host", "/v1/server-version", ""},
		{"missing scheme", "://api.example.test", ""},
		{"bad url escape", "https://api.example.test/%zz", ""},
		{"control character", "https://api.example.test/\x7f", ""},
		{"invalid port", "https://api.example.test:abc/v1", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := controlHost(test.in); got != test.want {
				t.Fatalf("controlHost(%q) = %q, want %q", test.in, got, test.want)
			}
		})
	}
}
