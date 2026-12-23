package runtimeattachment

import (
	"time"

	"github.com/pinksaucepasta/paperboat/shared/backoff"
)

// healthyRecheck bounds how long a healthy runtime carrier goes without asking the control plane
// for its attachment. The admission poll ticks every second; checking that often while nothing is
// wrong sent one POST per machine per second and kept the server's attachment rows hot. A preview or route change
// wakes a round through Config.Wake; this is the safety re-fetch for what publishes no event (an edge node's heartbeat
// going stale, server/internal/runtimeattachment/service.go:182), as the idle budget leaves 5 minutes (PR-03).
const healthyRecheck = 5 * time.Minute

// maxUnsettledRecheck caps the wait after rounds the server answered that still leave the machine without a publisher.
const maxUnsettledRecheck = 32 * time.Second

// roundPacer decides which poll ticks run a full attachment round. While the carriers are healthy a round runs every
// healthyRecheck, or sooner when half of the admission's remaining life has passed; a carrier that is lost runs one at
// once. A round that could not connect a carrier is followed when that carrier may be dialed again: asking the server
// every tick until then told it nothing new, 3,600 requests an hour from one machine whose edge did not answer. After a
// failed request the next tick is due, as the admission poll's own backoff paces those (Retry-After honoured). Prior
// art: tailscale waits out one backoff per failed map poll (control/controlclient/auto.go mapRoutine), cloudflared one
// per failed connection (retry/backoffhandler.go); neither asks its control plane in between.
type roundPacer struct {
	next      time.Time // zero: the next tick
	unsettled int
}

// due reports whether this tick runs a round; lost is true when a carrier the last round left ready no longer is.
func (p *roundPacer) due(now time.Time, lost bool) bool {
	return lost || !now.Before(p.next)
}

// healthy records a round without error whose wanted carriers are all ready.
func (p *roundPacer) healthy(now, expiresAt time.Time) {
	p.unsettled = 0
	p.next = now.Add(backoff.Spread(min(healthyRecheck, expiresAt.Sub(now)/2)))
}

// unhealthy records any other round: the next one follows at retryAt, zero for the next tick.
func (p *roundPacer) unhealthy(retryAt time.Time) { p.next = retryAt }

// settling records a round that failed nowhere and is not healthy either: each further one waits twice as long.
func (p *roundPacer) settling(now time.Time) {
	p.next = now.Add(min(time.Second<<min(p.unsettled, 16), maxUnsettledRecheck))
	p.unsettled++
}

// wake makes the next tick run a round: a machine event said what the last round fetched has changed.
func (p *roundPacer) wake() { p.next, p.unsettled = time.Time{}, 0 }
