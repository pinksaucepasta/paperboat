package connectorprotocol

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// OriginHost returns the host part of a route origin address ("host:port", unbracketed IPv6 host).
func OriginHost(address string) string {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return ""
	}
	return strings.Trim(host, "[]")
}

// OriginHostIsLoopback reports whether the origin is on this machine: localhost or a loopback IP.
// Certificate verification guards little on such a connection, so a route that turns it off for any
// other origin is allowed only by explicit choice and shows a warning (CLI and tunnel status).
func OriginHostIsLoopback(address string) bool {
	host := OriginHost(address)
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}

// OriginHostIsLocalhostOrIP reports whether the origin host is "localhost" or an IP literal. Neither
// can carry a real certificate name, so an https route to one presents the public hostname as SNI.
func OriginHostIsLocalhostOrIP(address string) bool {
	host := OriginHost(address)
	return strings.EqualFold(host, "localhost") || net.ParseIP(host) != nil
}

// ValidOriginHostName reports whether value is a bare host name for a Host header or TLS server name: an IP
// literal, "localhost" or dot-separated letters-digits-hyphen labels (at most 253 bytes), with no port,
// path, userinfo or whitespace.
func ValidOriginHostName(value string) bool {
	if net.ParseIP(value) != nil || strings.EqualFold(value, "localhost") {
		return true
	}
	if len(value) < 1 || len(value) > 253 || value != strings.TrimSpace(value) || strings.ContainsAny(value, "\x00\r\n\t /?#@:") {
		return false
	}
	for _, label := range strings.Split(value, ".") {
		if len(label) < 1 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

// RestorePublicHost undoes a route's Host rewrite in the origin's answer, as ngrok does: an app that
// was told it is originHost (localhost:3000) redirects there and scopes cookies to it, which the
// visitor's browser cannot reach or keep. A Location on originHost moves to https://publicHost and a
// cookie Domain naming originHost is dropped, so the cookie binds to the public host.
func RestorePublicHost(header http.Header, originHost, publicHost string) {
	if location, err := url.Parse(header.Get("Location")); err == nil && location.Host != "" && strings.EqualFold(location.Host, originHost) {
		location.Scheme, location.Host = "https", publicHost
		header.Set("Location", location.String())
	}
	originName := originHost
	if name, _, err := net.SplitHostPort(originHost); err == nil {
		originName = name
	}
	cookies := header.Values("Set-Cookie")
	for index, cookie := range cookies {
		parts := strings.Split(cookie, ";")
		kept := parts[:1]
		for _, attribute := range parts[1:] {
			name, value, _ := strings.Cut(strings.TrimSpace(attribute), "=")
			if strings.EqualFold(name, "domain") && strings.EqualFold(strings.TrimPrefix(value, "."), originName) {
				continue
			}
			kept = append(kept, attribute)
		}
		cookies[index] = strings.Join(kept, ";")
	}
}
