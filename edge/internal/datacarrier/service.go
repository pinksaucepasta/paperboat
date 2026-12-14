package datacarrier

import (
	"context"
	"time"
)

// ServiceConfig describes the edge listener set for connector-v1 carriers.
// Either transport may be enabled independently; when both are configured
// they share the same authenticated identity and route admission policy while
// remaining separate failure domains.
type ServiceConfig struct {
	Carrier Config
	TCP     *EndpointConfig
	QUIC    *EndpointConfig
	// OnFailure receives content-free HTTP diagnostics and a typed panic marker.
	// Fatal listener errors are returned to Accept for its final lifecycle owner.
	OnFailure func(context.Context, error)
	// RebindInterval is how often a live carrier's machine key is checked against the current admissions. Zero
	// means DefaultRebindInterval.
	RebindInterval time.Duration
}

// DefaultRebindInterval is how often a live carrier's machine key is checked against the current admissions.
const DefaultRebindInterval = 30 * time.Second
