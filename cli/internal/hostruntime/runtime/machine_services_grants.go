package runtime

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/shared/admission"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// machineServiceGrantFreshness is how long one successful authorize answers admission and lease
// polls for its exact binding, counted from before the request. With one lease poll interval and
// one bounded lookup (each at most admission.RevocationInterval) on top, a live stream renews at
// least every 10 seconds (server/docs/api.md "Native machine_service
// grants"; freshness bound in shared/docs/contracts/preview-tunnel-v1/contracts.md "Revocation and
// loss of authority"). Like Tailscale's netmap-pushed filter (ipn/ipnlocal/local.go
// UpdatePacketFilter, wgengine/filter/filter.go RunIn), connections are judged locally and control
// is asked once per window, and the machine events that can withdraw a grant drop them all.
const machineServiceGrantFreshness = 10*time.Second - 2*admission.RevocationInterval

// machineServiceGrantLimit bounds remembered grants; past it, lookups are answered but not kept.
const machineServiceGrantLimit = 4096

var errMachineServiceAuthorityInvalid = errors.New("machine service authority response invalid")

// machineServiceGrants coalesces server authorizations per exact binding (actor, sessions, target
// and generations): concurrent callers share one in-flight lookup and later ones reuse its success.
// Denials and failures are never kept.
type machineServiceGrants struct {
	changed <-chan struct{} // machine events that can withdraw a grant; nil without events
	mu      sync.Mutex
	until   map[nativeprivate.Binding]nativePrivateAuthority // ExpiresAt: how long the answer is kept, server clock
	pending map[nativeprivate.Binding]*machineServiceLookup
	epoch   uint64
}

type machineServiceLookup struct {
	done      chan struct{}
	authority nativePrivateAuthority
	err       error
}

// check runs the lookup to its own timeout so a caller that leaves does not fail the others that
// joined it; each caller waits only as long as its ctx.
func (g *machineServiceGrants) check(ctx context.Context, binding nativeprivate.Binding, authorize func(context.Context) (nativePrivateAuthority, error)) (nativePrivateAuthority, error) {
	key := binding
	key.ExpiresAt = binding.ExpiresAt.UTC() // one location, no monotonic reading: equal bindings are one key
	g.mu.Lock()
	select {
	case <-g.changed:
		// Lookups already in flight were asked before the change: neither kept nor joined.
		clear(g.until)
		clear(g.pending)
		g.epoch++
	default:
	}
	if known := g.until[key]; serverclock.Until(known.ExpiresAt) > 0 {
		g.mu.Unlock()
		return known, nil
	}
	lookup := g.pending[key]
	if lookup == nil {
		lookup = &machineServiceLookup{done: make(chan struct{})}
		if g.pending == nil {
			g.pending = map[nativeprivate.Binding]*machineServiceLookup{}
		}
		g.pending[key] = lookup
		epoch, lookupCtx := g.epoch, context.WithoutCancel(ctx)
		go func() {
			defer safego.Report()
			started, authority, err := serverclock.Now(), nativePrivateAuthority{}, errMachineServiceAuthorityInvalid
			defer func() { g.finish(key, lookup, epoch, started, authority, err) }()
			authority, err = authorize(lookupCtx)
		}()
	}
	g.mu.Unlock()
	select {
	case <-lookup.done:
		return lookup.authority, lookup.err
	case <-ctx.Done():
		return nativePrivateAuthority{}, ctx.Err()
	}
}

func (g *machineServiceGrants) finish(key nativeprivate.Binding, lookup *machineServiceLookup, epoch uint64, started time.Time, authority nativePrivateAuthority, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	defer close(lookup.done) // after the grant is kept, so a caller that saw it finish reuses it
	if g.pending[key] == lookup {
		delete(g.pending, key)
	}
	lookup.authority, lookup.err = authority, err
	if err != nil {
		delete(g.until, key)
		return
	}
	if epoch != g.epoch {
		return // asked before a machine event: never kept, and a newer grant stays
	}
	for _, bound := range []time.Time{key.ExpiresAt, started.Add(machineServiceGrantFreshness)} {
		if bound.Before(authority.ExpiresAt) {
			authority.ExpiresAt = bound
		}
	}
	if len(g.until) >= machineServiceGrantLimit {
		for remembered, known := range g.until {
			if serverclock.Until(known.ExpiresAt) <= 0 {
				delete(g.until, remembered)
			}
		}
		if len(g.until) >= machineServiceGrantLimit {
			return
		}
	}
	if g.until == nil {
		g.until = map[nativeprivate.Binding]nativePrivateAuthority{}
	}
	g.until[key] = authority
}
