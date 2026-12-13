package hostinstall

import (
	"errors"
	"testing"
)

// L3: the control URL rule both installers share: https with a host, or http to a loopback host only.
func TestValidControlURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://control.example":      true,
		"https://control.example:8443": true,
		"http://127.0.0.1:8080":        true,
		"http://localhost":             true,
		"http://[::1]:8080":            true,
		"http://control.example":       false,
		"https:///path":                false,
		"https://u:p@control.example":  false,
		"https://control.example/?a=1": false,
		"https://control.example/#a":   false,
		"file:///c:/x":                 false,
	} {
		if err := ValidControlURL(raw); (err == nil) != ok || err != nil && !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%q: err = %v, want ok %v", raw, err, ok)
		}
	}
}

// T1: an empty, unparsable or hostless control URL is refused.
func TestValidControlURLRefusesMissingOrHostless(t *testing.T) {
	for _, raw := range []string{"", "not a url", "https://", "control.example"} {
		if err := ValidControlURL(raw); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%q: err = %v", raw, err)
		}
	}
}
