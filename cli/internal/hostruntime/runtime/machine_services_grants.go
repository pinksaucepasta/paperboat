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

// machineServiceGrantFreshness is how long one successful authorize answers admission and lease polls
// for its exact binding, counted from before the request. With a poll interval and a bounded lookup on
// top, a live stream renews at least every 10 seconds (server/docs/api.md "Native machine_service
// grants"). Connections are judged locally, and events that can withdraw a grant drop them all.
const machineServiceGrantFreshness = 10*time.Second - 2*admission.RevocationInterval

// machineServiceGrantLimit bounds remembered grants; past it, lookups are answered but not kept.
const machineServiceGrantLimit = 4096

// exitOutageLimit is how long this exit node goes on for a login after the server last confirmed its access, while the
// server does not answer. A refusal or a change of access ends it at once, as for every other private access.
const exitOutageLimit = time.Hour

var errMachineServiceAuthorityInvalid = errors.New("machine service authority response invalid")

// machineServiceGrants coalesces server authorizations per exact binding (actor, sessions, target
// and generations): concurrent callers share one in-flight lookup and later ones reuse its success.
// Denials and failures are never kept. Only an exit node in use outlives a server that does not answer (exitOutageLimit).
type machineServiceGrants struct {
	changed <-chan struct{} // machine events that can withdraw a grant; nil without events
	mu      sync.Mutex
	until   map[nativeprivate.Binding]nativePrivateAuthority // ExpiresAt: how long the answer is kept, server clock
	pending map[nativeprivate.Binding]*machineServiceLookup
	epoch   uint64
	exits   map[nativeprivate.Binding]nativePrivateAuthority // by exitAccess: the last answer, until exitOutageLimit
	silent  time.Time                                        // the server did not answer: exits are not asked about again until then
}

// exitAccess is what an exit node's binding shares with those to other destinations at the same port: who, by which
// access. ok is false for every other kind, whose target is part of what was allowed.
func exitAccess(binding nativeprivate.Binding) (_ nativeprivate.Binding, ok bool) {
	binding.TargetAddress, binding.ExpiresAt = "", time.Time{}
	return binding, binding.ResourceKind == nativeprivate.KindExit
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
		clear(g.exits)
		g.epoch++
	default:
	}
	if known := g.until[key]; serverclock.Until(known.ExpiresAt) > 0 {
		g.mu.Unlock()
		return known, nil
	}
	if access, ok := exitAccess(key); ok && serverclock.Until(g.silent) > 0 && serverclock.Until(g.exits[access].ExpiresAt) > 0 {
		defer g.mu.Unlock()
		return g.exits[access], nil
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
	access, exit := exitAccess(key)
	if err != nil {
		delete(g.until, key)
		if exit && errors.Is(err, admission.ErrRevoked) {
			delete(g.exits, access)
		} else if known := g.exits[access]; exit && serverclock.Until(known.ExpiresAt) > 0 {
			lookup.authority, lookup.err = known, nil
			g.silent = serverclock.Now().Add(machineServiceGrantFreshness)
		}
		return
	}
	if epoch != g.epoch {
		return // asked before a machine event: never kept, and a newer grant stays
	}
	if exit {
		g.silent = time.Time{}
		g.keepExit(access, nativePrivateAuthority{ExpiresAt: started.Add(exitOutageLimit), Denied: authority.Denied})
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

func (g *machineServiceGrants) keepExit(access nativeprivate.Binding, authority nativePrivateAuthority) {
	if _, known := g.exits[access]; !known && len(g.exits) >= machineServiceGrantLimit {
		for other, answer := range g.exits {
			if serverclock.Until(answer.ExpiresAt) <= 0 {
				delete(g.exits, other)
			}
		}
		if len(g.exits) >= machineServiceGrantLimit {
			return
		}
	}
	if g.exits == nil {
		g.exits = map[nativeprivate.Binding]nativePrivateAuthority{}
	}
	g.exits[access] = authority
}
