package mint

import (
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
)

// Native private grant kinds: a machine's own loopback port (machine_service), a LAN host or range the machine
// publishes (machine_lan_service) and a destination reached through an exit node (machine_exit). All three carry the
// machine's installation, boot, policy and announcement fences.
func nativeFencedKind(kind string) bool {
	return kind == "machine_service" || kind == "machine_lan_service" || kind == "machine_exit"
}

var nativeTargetLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ValidNativeTarget reports whether address may be the target of a native private grant of kind. A machine service is
// the machine's own loopback port. A LAN service or exit target is host:port with a canonical port, where an IP literal
// is never loopback, link-local (169.254.169.254 included), multicast, unspecified, broadcast or a metadata address (an
// exit target also never private), and a name is lowercase, has at least two labels and is not localhost, .local or
// .lan. Only the shape is checked here: the machine resolves names itself and checks every address before it dials.
func ValidNativeTarget(kind, address string) bool {
	host, port, err := net.SplitHostPort(address)
	n, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || portErr != nil || n == 0 || strconv.FormatUint(n, 10) != port {
		return false
	}
	switch kind {
	case "machine_service":
		return host == "127.0.0.1" || host == "::1"
	case "machine_lan_service", "machine_exit":
	default:
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		check := lanaddr.Blocked
		if kind == "machine_exit" {
			check = lanaddr.PublicOnly
		}
		_, refused := check(ip)
		return !refused
	}
	labels := strings.Split(host, ".")
	if len(host) > 253 || len(labels) < 2 || host == "localhost" {
		return false
	}
	for _, l := range labels {
		if !nativeTargetLabel.MatchString(l) {
			return false
		}
	}
	last := labels[len(labels)-1]
	if _, err := strconv.Atoi(last); err == nil || last == "localhost" || last == "local" || last == "lan" {
		return false
	}
	return true
}
