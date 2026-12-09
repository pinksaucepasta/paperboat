// Package carriertunnel is the HTTPS fallback for networks whose firewall inspects TLS: a WebSocket on the edge's
// public 443, verified with the system roots and sent through the client's proxy, whose byte stream carries the
// carrier's own pinned mutual TLS unchanged (the edge carrier, or the relay's WSS next to that edge).
//
// The outer leg carries no trust and no secrets: an inspecting proxy that terminates it sees only the inner TLS
// records, and the machine still proves its key with today's TLS 1.3 client certificate inside. Nothing here
// relaxes a pin; the outer leg is transport only. Prior art: Tailscale's control protocol runs its own
// authenticated channel inside an HTTP upgrade for the same reason.
package carriertunnel

import (
	"errors"
	"io"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// Path is the tunnel's only HTTP path.
const Path = "/_paperboat/carrier-tunnel"

// Subprotocol is the tunnel's WebSocket subprotocol; both ends require it.
const Subprotocol = "paperboat-carrier-tunnel-v1"

// Target names what the edge connects a tunnel to. It is a fixed enum: the address behind each comes from the
// edge's own configuration, never from the request.
type Target string

const (
	TargetEdge  Target = "edge"
	TargetRelay Target = "relay"
)

// pingEvery keeps idle tunnels alive through proxies that time out quiet CONNECTs, and finds dead ones.
const (
	pingEvery   = 30 * time.Second
	pingTimeout = 15 * time.Second
	// dialTimeout bounds the outer dial and upgrade when the caller's context has no sooner deadline.
	dialTimeout = 10 * time.Second
)

var (
	// ErrURL is a tunnel URL that is not exactly wss://<host>/_paperboat/carrier-tunnel?to=<edge|relay>.
	ErrURL = errors.New("carrier tunnel URL is invalid")
	// ErrHost is a node label or base domain that cannot form a tunnel name.
	ErrHost = errors.New("carrier tunnel host is invalid")
	// ErrProtocol is an upgrade answered without the tunnel subprotocol.
	ErrProtocol = errors.New("carrier tunnel protocol rejected")
)

func validTarget(t Target) bool { return t == TargetEdge || t == TargetRelay }

// validLabel reports whether s is one lowercase DNS label: letters, digits and inner dashes, at most 63 bytes.
func validLabel(s string) bool {
	if s == "" || len(s) > 63 || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func validHostname(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	labels := strings.Split(s, ".")
	if len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if !validLabel(l) {
			return false
		}
	}
	// A name, never an address: the top-level label holds a letter (rules out 127.0.0.1 and other IP literals).
	return strings.ContainsFunc(labels[len(labels)-1], func(r rune) bool { return r >= 'a' && r <= 'z' })
}

// Host is the tunnel name of a node. nodeLabel is the first DNS label of the node's NodeName ("<region>-<label>");
// runtimeBaseDomain is the edge's runtime_base_domain, whose platform wildcard certificate every edge already
// serves. This is the only place the name is decided: the server publishes it and the edge answers for it.
func Host(nodeLabel, runtimeBaseDomain string) (string, error) {
	nodeLabel = strings.ToLower(nodeLabel)
	runtimeBaseDomain = strings.ToLower(strings.TrimSuffix(runtimeBaseDomain, "."))
	// machine-* names belong to machines' runtime hosts under the same domain; a tunnel must never take one.
	if !validLabel(nodeLabel) || strings.HasPrefix(nodeLabel, "machine-") || !validHostname(runtimeBaseDomain) {
		return "", ErrHost
	}
	host := nodeLabel + "." + runtimeBaseDomain
	if len(host) > 253 {
		return "", ErrHost
	}
	return host, nil
}

// URL builds the tunnel URL for host and target (port 443 implied).
func URL(host string, t Target) (string, error) {
	host = strings.ToLower(host)
	if !validHostname(host) || !validTarget(t) {
		return "", ErrURL
	}
	return "wss://" + host + Path + "?to=" + string(t), nil
}

// ParseURL is the client's strict check of a server-supplied tunnel URL: wss, no userinfo, port empty or 443, the
// exact path, a query of exactly to=<edge|relay>, no fragment. It returns the lowercase host and the target.
func ParseURL(raw string) (string, Target, error) {
	if len(raw) > 512 {
		return "", "", ErrURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "wss" || u.User != nil || u.Opaque != "" || u.Fragment != "" || u.RawFragment != "" || u.Path != Path || u.RawPath != "" {
		return "", "", ErrURL
	}
	if port := u.Port(); port != "" && port != "443" {
		return "", "", ErrURL
	}
	host := u.Hostname()
	if host != strings.ToLower(host) || !validHostname(host) {
		return "", "", ErrURL
	}
	if u.RawQuery != "to="+string(TargetEdge) && u.RawQuery != "to="+string(TargetRelay) {
		return "", "", ErrURL
	}
	return host, Target(strings.TrimPrefix(u.RawQuery, "to=")), nil
}

// preamble is "PBTUN1 <addr:port>\n"; maxPreamble bounds its read.
const (
	preambleMagic = "PBTUN1 "
	maxPreamble   = 64
)

// ErrPreamble is a missing, oversized or malformed relay preamble.
var ErrPreamble = errors.New("carrier tunnel preamble is invalid")

// WritePreamble sends the outer client's address first on the edge's loopback connection to the co-located relay,
// so the relay's per-address limits and logs see the real client.
func WritePreamble(w io.Writer, client netip.AddrPort) error {
	if !client.IsValid() || client.Addr().Zone() != "" {
		return ErrPreamble
	}
	line := preambleMagic + netip.AddrPortFrom(client.Addr().Unmap(), client.Port()).String() + "\n"
	if len(line) > maxPreamble {
		return ErrPreamble
	}
	_, err := io.WriteString(w, line)
	return err
}

// ReadPreamble reads the preamble one byte at a time, so nothing after it is consumed: the inner TLS starts at the
// next byte.
func ReadPreamble(r io.Reader) (netip.AddrPort, error) {
	var line []byte
	var b [1]byte
	for len(line) < maxPreamble {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return netip.AddrPort{}, ErrPreamble
		}
		if b[0] == '\n' {
			s, ok := strings.CutPrefix(string(line), preambleMagic)
			if !ok {
				return netip.AddrPort{}, ErrPreamble
			}
			client, err := netip.ParseAddrPort(s)
			if err != nil || client.Addr().Zone() != "" || client.Addr().Is4In6() || client.Port() == 0 || client.String() != s {
				return netip.AddrPort{}, ErrPreamble
			}
			return client, nil
		}
		line = append(line, b[0])
	}
	return netip.AddrPort{}, ErrPreamble
}
