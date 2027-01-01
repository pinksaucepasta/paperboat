package tunnellease

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
)

// exitAccess is the last access each exit node accepted, by the port it was for. An exit node in use goes on with it while
// the server is away: the exit node itself knows whether it still stands, and asks the server as soon as that answers.
type exitAccess struct {
	mu     sync.Mutex
	known  map[exitKey]api.NativePrivateGrant
	silent time.Time // the server did not answer: it is not asked first again until then
}

type exitKey struct{ machineID, workspace, port string }

// exitServerSilence is how long connections go to the exit node first after the server did not answer.
const exitServerSilence = 30 * time.Second

// exitGrantWait is how long the server gets for the grant while an access is known: the rest of the caller's time is for the
// exit node.
var exitGrantWait = 3 * time.Second

func exitKeyOf(target lanroute.Target) exitKey {
	_, port, _ := net.SplitHostPort(target.Address)
	return exitKey{target.MachineID, target.Workspace, port}
}

// dialExit is dialGranted for an exit node. When the server does not answer, or has the exit node offline (after an outage
// it takes a machine for online again only once that has reported), the exit node is asked under the last access. The server's
// no is final.
func (a *NativePrivateTCPAccess) dialExit(ctx context.Context, target lanroute.Target) (net.Conn, error) {
	if a == nil || ctx == nil {
		return nil, ErrPrivateTCPClientInvalid
	}
	key := exitKeyOf(target)
	a.exits.mu.Lock()
	last, known := a.exits.known[key]
	silent := time.Now().Before(a.exits.silent)
	a.exits.mu.Unlock()
	if known && (silent || target.Offline) {
		if conn, stands, err := a.dialLastAccess(ctx, target, key, last); stands {
			return conn, err
		}
		known = false
	}
	if target.Offline {
		return nil, lanroute.ErrOffline
	}
	wait := time.Duration(0)
	if known {
		wait = exitGrantWait
	}
	conn, grant, err := a.dialGranted(ctx, target, wait)
	if err == nil {
		a.exits.mu.Lock()
		defer a.exits.mu.Unlock()
		if a.exits.known == nil {
			a.exits.known = map[exitKey]api.NativePrivateGrant{}
		}
		a.exits.known[key], a.exits.silent = grant, time.Time{}
		return conn, nil
	}
	if !known || grant.Credential != "" || ctx.Err() != nil {
		return nil, err
	}
	var answer *api.APIError
	answered := errors.As(err, &answer) && answer.Status < http.StatusInternalServerError
	// A request held back after a 401 has no answer of its own. denied_by_rule is about one destination, not about the access.
	if errors.Is(err, api.ErrUnauthenticated) || answered && answer.Status == http.StatusForbidden && answer.Code != "denied_by_rule" {
		a.forgetExit(key, last)
		return nil, err
	}
	if answered && answer.Code != "machine_offline" {
		return nil, err
	}
	if !answered {
		a.exits.mu.Lock()
		a.exits.silent = time.Now().Add(exitServerSilence)
		a.exits.mu.Unlock()
	}
	conn, stands, lastErr := a.dialLastAccess(ctx, target, key, last)
	if !stands {
		return nil, err
	}
	return conn, lastErr
}

func (a *NativePrivateTCPAccess) forgetExit(key exitKey, last api.NativePrivateGrant) {
	a.exits.mu.Lock()
	defer a.exits.mu.Unlock()
	if a.exits.known[key].Target.AccessSessionID == last.Target.AccessSessionID {
		delete(a.exits.known, key)
	}
}

// dialLastAccess opens target under last. stands is false when the exit node cannot be reached, and when it does not take the
// access, which is then forgotten; a destination that cannot be reached is the answer, like a caller that gave up.
func (a *NativePrivateTCPAccess) dialLastAccess(ctx context.Context, target lanroute.Target, key exitKey, last api.NativePrivateGrant) (conn net.Conn, stands bool, err error) {
	now := a.config.Now()
	last.Target.TargetAddress, last.ExpiresAt = target.Address, now.Add(time.Minute)
	binding, err := last.Binding()
	if err != nil {
		return nil, false, err
	}
	header, err := streamauth.NewOfflineExit(nativePrivateOperationID(), nativePrivateOperationID(), last.ExpiresAt, a.config.MaximumBytes, binding)
	if err != nil {
		return nil, false, err
	}
	opened, err := a.openHeader(ctx, header, last, a.config.DialKnown)
	if err == nil {
		return opened, true, nil
	}
	err = lanDialError(err)
	var destination nativeprivate.TargetFailure
	if ctx.Err() != nil || errors.As(err, &destination) {
		return nil, true, err
	}
	if errors.Is(err, errAccessRefused) {
		a.forgetExit(key, last)
	}
	return nil, false, err
}
