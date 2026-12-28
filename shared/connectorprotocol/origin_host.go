package connectorprotocol

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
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

// ServiceOriginAllowed reports whether a route may open address on another device: only as a published service, whose
// address the server filled in, and never one no tunnel opens. A name is checked again by the machine, at every dial.
func ServiceOriginAllowed(serviceID, address string) bool {
	host := OriginHost(address)
	if ValidateIdentifier(serviceID) != nil || host == "" {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == "" && !lanaddr.TunnelBlocked(ip)
	}
	return strings.Contains(host, ".") && ValidOriginHostName(host)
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

// RestorePublicHost moves what the origin's answer says about originHost ("host:port", or a bare Host header) to the
// public host: an app that was told it is originHost (localhost:3000), or that knows only its own address, redirects
// there and scopes cookies to it, which the visitor's browser cannot reach or keep. A Location or Content-Location on
// originHost moves to https://publicHost and a cookie Domain naming originHost is dropped, so the cookie binds to the
// public host. Prior art: netbird proxy/internal/proxy/reverseproxy.go rewriteLocationFunc.
func RestorePublicHost(header http.Header, originHost, publicHost string) {
	for _, name := range []string{"Location", "Content-Location"} {
		if location, err := url.Parse(header.Get(name)); err == nil && location.Host != "" && onAuthority(location, originHost) {
			location.Scheme, location.Host = "https", publicHost
			header.Set(name, location.String())
		}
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

// onAuthority reports whether location is on authority; a location without a port is on its scheme's own (80 or 443).
func onAuthority(location *url.URL, authority string) bool {
	if strings.EqualFold(location.Host, authority) {
		return true
	}
	host, port, err := net.SplitHostPort(authority)
	return err == nil && location.Port() == "" && strings.EqualFold(location.Hostname(), host) &&
		(location.Scheme == "http" && port == "80" || location.Scheme == "https" && port == "443")
}
