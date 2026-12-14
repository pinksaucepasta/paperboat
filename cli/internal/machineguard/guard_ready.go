package machineguard

import (
	"time"
)

// macpool-6 at load 13-21: a 10 s wait with 500 ms probes timed out and rolled back a rev12->rev15 update that
// passes idle.
// The guard used to open its control socket only after its rules and its local CA (up to guardTrustTimeout); it now
// opens it after the rules, but the budget stays (an older guard being replaced still waits for its CA).
const (
	guardTrustTimeout   = 2 * time.Minute
	guardProbeTimeout   = 2 * time.Second
	guardReadyStability = 300 * time.Millisecond
)
