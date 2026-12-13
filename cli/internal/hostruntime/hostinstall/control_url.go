package hostinstall

import (
	"fmt"
	"net/url"
	"strings"
)

// ValidControlURL accepts an https URL with a host, or http to a loopback host (development servers).
func ValidControlURL(raw string) error {
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, "\x00\r\n\t ") {
		return fmt.Errorf("%w: control URL", ErrInvalidRequest)
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("%w: control URL %q", ErrInvalidRequest, raw)
	}
	switch parsed.Scheme {
	case "https":
		return nil
	case "http":
		host := parsed.Hostname()
		if host == "localhost" || host == "127.0.0.1" || host == "::1" {
			return nil
		}
	}
	return fmt.Errorf("%w: control URL %q must use https", ErrInvalidRequest, raw)
}
