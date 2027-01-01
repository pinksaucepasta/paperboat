package runtime

import (
	"context"
	"errors"
	"maps"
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

// outageLimit is how long an open private stream, and new ones through this exit node in use, go on after the server last
// confirmed the access, while the server does not answer. A refusal ends them at once.
const outageLimit = time.Hour

var errMachineServiceAuthorityInvalid = errors.New("machine service authority response invalid")

// machineServiceGrants coalesces server authorizations per exact binding (actor, sessions, target
// and generations): concurrent callers share one in-flight lookup and later ones reuse its success.
// Denials and failures are never kept. Only an exit node in use outlives a server that does not answer (outageLimit).
type machineServiceGrants struct {
	changed <-chan struct{} // machine events that can withdraw a grant; nil without events
	mu      sync.Mutex
	until   map[nativeprivate.Binding]nativePrivateAuthority // ExpiresAt: how long the answer is kept, server clock
	pending map[nativeprivate.Binding]*machineServiceLookup
	epoch   uint64
	exits   map[nativeprivate.Binding]nativePrivateAuthority // by accessOf: the last answer, until outageLimit
	silent  time.Time                                        // the server did not answer: exits are not asked about again until then
	// confirmed is when the server last confirmed each access (accessOf). A change of access does not clear it: what is open
	// then still ends at outageLimit when the server never answers again.
	confirmed map[nativeprivate.Binding]time.Time
}

// accessOf is the access a binding is under: who, to what. Through an exit node it covers every destination at the port; for
// every other kind the target is part of what was allowed.
func accessOf(binding nativeprivate.Binding) (_ nativeprivate.Binding, exit bool) {
	binding.ExpiresAt = time.Time{}
	if exit = binding.ResourceKind == nativeprivate.KindExit; exit {
		binding.TargetAddress = ""
	}
	return binding, exit
}

// outlived reports whether the server last confirmed access longer than outageLimit ago. Called under g.mu.
func (g *machineServiceGrants) outlived(access nativeprivate.Binding) bool {
	at, known := g.confirmed[access]
	return known && passed(at.Add(outageLimit))
}

// passed reports whether at is over, by the monotonic clock or by the wall clock: the first stands still while a computer sleeps.
func passed(at time.Time) bool {
	now := serverclock.Now()
	return !now.Before(at) || !now.Round(0).Before(at.Round(0))
}

// confirm notes the server's yes at a time. Entries nothing can still be open under go: a stream looks at least every
// admission.MaxPollRetryAfter. Called under g.mu.
func (g *machineServiceGrants) confirm(access nativeprivate.Binding, at time.Time) {
	if g.confirmed == nil {
		g.confirmed = map[nativeprivate.Binding]time.Time{}
	}
	if len(g.confirmed) >= machineServiceGrantLimit {
		maps.DeleteFunc(g.confirmed, func(_ nativeprivate.Binding, at time.Time) bool {
			return passed(at.Add(outageLimit + 2*admission.MaxPollRetryAfter))
		})
	}
	if at.After(g.confirmed[access]) {
		g.confirmed[access] = at
	}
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
	if access, exit := accessOf(key); exit && serverclock.Until(g.silent) > 0 && !passed(g.exits[access].ExpiresAt) {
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
		g.mu.Lock()
		defer g.mu.Unlock()
		if access, _ := accessOf(key); g.outlived(access) { // a server that hangs answers no lookup in time
			return nativePrivateAuthority{}, admission.ErrRevoked
		}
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
	access, exit := accessOf(key)
	if err != nil {
		delete(g.until, key)
		if errors.Is(err, admission.ErrRevoked) {
			delete(g.exits, access)
		} else if g.outlived(access) {
			lookup.err = admission.ErrRevoked
		} else if known := g.exits[access]; exit && !passed(known.ExpiresAt) {
			lookup.authority, lookup.err = known, nil
			g.silent = serverclock.Now().Add(machineServiceGrantFreshness)
		}
		return
	}
	g.confirm(access, started)
	if epoch != g.epoch {
		return // asked before a machine event: never kept, and a newer grant stays
	}
	if exit {
		g.silent = time.Time{}
		g.keepExit(access, nativePrivateAuthority{ExpiresAt: started.Add(outageLimit), Denied: authority.Denied})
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
			if passed(answer.ExpiresAt) {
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
