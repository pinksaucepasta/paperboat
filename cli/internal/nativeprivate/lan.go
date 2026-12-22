package nativeprivate

import (
	"net"
	"net/netip"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
)

// The LAN kinds make the remote machine dial a host on its own network (a published LAN service) or, for an exit
// node, on the internet. Unlike the other kinds their target is never the machine's loopback.
const (
	KindLANService = "machine_lan_service"
	KindExit       = "machine_exit"
)

// LAN reports whether kind dials off the machine (machine_lan_service or machine_exit).
func LAN(kind string) bool { return kind == KindLANService || kind == KindExit }

// Fenced reports whether kind carries the actor, installation, boot, policy and announcement fences.
func Fenced(kind string) bool { return kind == "machine_service" || LAN(kind) }

// HostName reports a DNS name a LAN binding may carry: at least two labels of [a-z0-9-] (≤63 each, ≤253 total),
// a non-numeric last label, and never .local or .lan (mDNS and home-router names are hints, never resolved by us).
func HostName(host string) bool {
	host = strings.ToLower(host)
	labels := strings.Split(host, ".")
	if len(host) > 253 || len(labels) < 2 || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".lan") {
		return false
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return strings.Trim(labels[len(labels)-1], "0123456789") != ""
}

// lanTarget checks a LAN binding's "host:port" syntactically: a canonical port and either a canonical IP literal
// that is not refused or a host name. Resolution and the full checks run on the remote machine before it dials.
func lanTarget(address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil || !canonicalPort(port) {
		return false
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		_, refused := lanaddr.Blocked(addr)
		return addr.String() == host && !refused
	}
	return HostName(host)
}
