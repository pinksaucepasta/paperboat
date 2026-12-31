package connectorprotocol

// OriginFailureHeader carries why a host could not reach a route's origin to the edge, which shows
// the matching page. The host sets it after stripping every X-Paperboat-* header the origin sent,
// so the edge can trust it. Its values are the origin-failure codes below.
const OriginFailureHeader = "X-Paperboat-Origin-Failure"

// Origin-failure codes: the host's origin-health result, also reported to the control plane.
const (
	OriginRefused            = "refused"
	OriginTimeout            = "timeout"
	OriginTLS                = "tls"
	OriginCertificateChanged = "certificate_changed"
	// OriginBlocked is an address no tunnel opens (lanaddr.TunnelBlocked), another device for a tunnel that
	// only serves its own machine, or Paperboat's own port there.
	OriginBlocked = "blocked"
	// OriginUDPOverTCP is no failure: a UDP route is served, but over the machine's TCP connection, which is slower.
	OriginUDPOverTCP  = "udp_over_tcp"
	OriginUnreachable = "unreachable"
)
