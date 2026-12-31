package machineguard

import (
	"time"
)

// The budget is generous: a loaded host can take well over 10 s to start the guard, and an older guard being replaced
// may still be waiting for its local CA; giving up too early rolls back a good update.
const (
	guardTrustTimeout   = 2 * time.Minute
	guardProbeTimeout   = 2 * time.Second
	guardReadyStability = 300 * time.Millisecond
)
