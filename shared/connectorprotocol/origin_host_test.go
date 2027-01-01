package connectorprotocol

import (
	"net/http"
	"testing"
)

func TestOriginHostClasses(t *testing.T) {
	for address, want := range map[string][2]bool{
		"localhost:443":           {true, true},
		"LOCALHOST:443":           {true, true},
		"127.0.0.1:8443":          {true, true},
		"127.9.9.9:443":           {true, true},
		"[::1]:443":               {true, true},
		"10.0.0.5:443":            {false, true},
		"[2001:db8::1]:443":       {false, true},
		"app.internal:443":        {false, false},
		"localhost.evil.test:443": {false, false},
		"not-an-address":          {false, false},
	} {
		if got := OriginHostIsLoopback(address); got != want[0] {
			t.Errorf("OriginHostIsLoopback(%q) = %v", address, got)
		}
		if got := OriginHostIsLocalhostOrIP(address); got != want[1] {
			t.Errorf("OriginHostIsLocalhostOrIP(%q) = %v", address, got)
		}
	}
}

func TestValidOriginHostName(t *testing.T) {
	for value, want := range map[string]bool{
		"localhost": true, "127.0.0.1": true, "::1": true, "app.example.test": true, "my-app.local": true,
		"": false, "app.example.test:8080": false, "http://app": false, "a b": false, "app/": false, "-bad.test": false,
		"bad-.test": false, "a..b": false, "user@host": false, "ex\nample.test": false, "under_score.test": false,
	} {
		if got := ValidOriginHostName(value); got != want {
			t.Errorf("ValidOriginHostName(%q) = %v, want %v", value, got, want)
		}
	}
}

// An app that redirects to its own address names the public host again; a redirect anywhere else is left alone.
func TestRestorePublicHostMovesOnlyTheOriginsOwnAddress(t *testing.T) {
	for _, test := range []struct{ origin, location, want string }{
		{"192.168.31.20:8000", "http://192.168.31.20:8000/login?next=%2F#top", "https://app.example.test/login?next=%2F#top"},
		{"192.168.31.20:8000", "https://192.168.31.20:8000/", "https://app.example.test/"},
		{"192.168.31.20:80", "http://192.168.31.20/login", "https://app.example.test/login"},
		{"192.168.31.20:443", "https://192.168.31.20/login", "https://app.example.test/login"},
		{"[fd00::20]:8000", "http://[fd00::20]:8000/login", "https://app.example.test/login"},
		{"[fd00::20]:80", "http://[fd00::20]/login", "https://app.example.test/login"},
		{"nas.example.test:5000", "http://NAS.example.test:5000/x", "https://app.example.test/x"},
		{"192.168.31.20:80", "https://192.168.31.20/login", ""},
		{"192.168.31.20:8000", "http://192.168.31.20/login", ""},
		{"192.168.31.20:8000", "http://192.168.31.20:9000/", ""},
		{"192.168.31.20:8000", "http://192.168.31.21:8000/", ""},
		{"192.168.31.20:8000", "https://login.example.test/?back=http://192.168.31.20:8000/", ""},
		{"192.168.31.20:8000", "/login", ""},
		{"192.168.31.20:8000", "", ""},
	} {
		want := test.want
		if want == "" {
			want = test.location
		}
		header := http.Header{"Location": {test.location}, "Content-Location": {test.location}}
		RestorePublicHost(header, test.origin, "app.example.test")
		if header.Get("Location") != want || header.Get("Content-Location") != want {
			t.Errorf("%s from %s: %q, want %q", test.location, test.origin, header, want)
		}
	}
}
