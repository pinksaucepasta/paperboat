package edgehttp

import "github.com/pinksaucepasta/paperboat/shared/addrlimit"

// Edge-wide limits per client address: the flood floor. The limiter is shared/addrlimit; these are the
// edge's rates.
var (
	// One address's HTTP requests (any number of links) and new WebSocket upgrades on this edge.
	addressRequestRate = addrlimit.Rate{PerSecond: 100, Burst: 3000}
	addressUpgradeRate = addrlimit.Rate{PerSecond: 20, Burst: 40}
	// One address's TLS handshakes on the shared 443 listener.
	addressHandshakeRate = addrlimit.Rate{PerSecond: 20, Burst: 50}
)
