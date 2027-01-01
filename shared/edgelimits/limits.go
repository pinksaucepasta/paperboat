// Package edgelimits is the edge's byte limits on public ingress: how fast one publication and one account
// may move bytes on one edge process, and how large one request body may be. Pacing shapes and never refuses: popularity is not abuse, so requests and
// connections are not counted here (floods are stopped per client IP, and the plan's bandwidth allowance is
// the user-facing limit). The server sends the one set to every edge in its heartbeat answer.
package edgelimits

import (
	"errors"
)

// ErrInvalid reports a limit set an edge must not apply.
var ErrInvalid = errors.New("edge ingress limits invalid")

// minimumByteBurst is the edge's pacing chunk: a smaller burst could never pass one chunk.
const minimumByteBurst = 32 << 10

// Limit paces one key (a publication or an account) on one edge process.
type Limit struct {
	BytesPerSecond int64 `json:"bytes_per_second"`
	ByteBurst      int   `json:"byte_burst"`
}

// IngressLimits is the whole set an edge applies.
type IngressLimits struct {
	Publication Limit `json:"publication"`
	Account     Limit `json:"account"`
	// MaxRequestBytes is the largest body of one request; 0 is no limit.
	MaxRequestBytes int64 `json:"max_request_bytes"`
}

// Default is the set used until the server sends one, and the server's own default. One publication's byte
// rate stays above one stream's 150 Mbit/s target.
func Default() IngressLimits {
	return IngressLimits{
		Publication: Limit{BytesPerSecond: 24 << 20, ByteBurst: 1 << 20},
		Account:     Limit{BytesPerSecond: 32 << 20, ByteBurst: 1 << 20},

		MaxRequestBytes: 2_000_000_000,
	}
}

func (l Limit) validate() error {
	if l.BytesPerSecond < minimumByteBurst || l.BytesPerSecond > 100<<30 || l.ByteBurst < minimumByteBurst || l.ByteBurst > 1<<30 {
		return ErrInvalid
	}
	return nil
}

// Validate rejects a set with a missing, zero or absurd value, or an account rate below its
// publication's. The zero byte limits (both) mean no pacing: a customer-owned edge is sent the zero set, since
// every cap is Paperboat's limit on hosted traffic and the edge enforces only what it is told.
func (l IngressLimits) Validate() error {
	if l.MaxRequestBytes < 0 {
		return ErrInvalid
	}
	if l.Publication == (Limit{}) && l.Account == (Limit{}) {
		return nil
	}
	if l.Publication.validate() != nil || l.Account.validate() != nil || l.Account.BytesPerSecond < l.Publication.BytesPerSecond {
		return ErrInvalid
	}
	return nil
}
