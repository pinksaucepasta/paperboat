package daemoncmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

// OwnerStoppedStatus is what `pb service status` and `pb doctor` print for a machine its owner stopped.
const OwnerStoppedStatus = "offline (stopped by owner)"

const ownerRequestTimeout = 5 * time.Second

// hostdOwnerSettle bounds the hostd restart into the asked-for mode (service manager restart included).
var hostdOwnerSettle = 90 * time.Second

// errNoHostd: this account has no installed hostd (not paired), so only the user daemon exists.
var errNoHostd = errors.New("no Paperboat machine service is installed for this account")

// hostdOwnerControl sends one owner operation to this account's hostd.
var hostdOwnerControl = func(ctx context.Context, operation string) (bool, error) {
	client, err := installedHostdOwnerClient(ownerRequestTimeout)
	if errors.Is(err, os.ErrNotExist) {
		return false, errNoHostd
	}
	if err != nil {
		return false, err
	}
	requestCtx, cancel := context.WithTimeout(ctx, ownerRequestTimeout)
	defer cancel()
	return hostdproto.ControlOwner(requestCtx, client, operation)
}

// OwnerStopped reports whether the owner stopped this machine (`pb service stop`). Any failure to ask
// (no hostd, hostd restarting) answers false: callers then behave as before.
func OwnerStopped(ctx context.Context) bool {
	stopped, err := hostdOwnerControl(ctx, hostdproto.OwnerState)
	return err == nil && stopped
}

// UndoOwnerStop brings the machine service of a machine its owner stopped back, as pb service start does first;
// the caller then starts the local daemon. A computer without hostd has only the daemon.
func UndoOwnerStop(ctx context.Context) error {
	if err := setOwnerStopped(ctx, false); !errors.Is(err, errNoHostd) {
		return err
	}
	return nil
}

var ownerPollInterval = 500 * time.Millisecond

// setHostdOwnerStopped asks hostd to park (stopped) or serve, then waits until the restarted hostd answers
// in that mode. errNoHostd is returned unchanged so the caller can skip a machine without hostd.
func setHostdOwnerStopped(ctx context.Context, stopped bool) error {
	operation := hostdproto.OwnerStart
	if stopped {
		operation = hostdproto.OwnerStop
	}
	settleCtx, cancel := context.WithTimeout(ctx, hostdOwnerSettle)
	defer cancel()
	// An update swaps hostd generations: between the old one stopping and the new one binding the socket nothing
	// answers. Retry the ask until a hostd takes it, so the request is not lost (tailscale safesocket.ConnectContext
	// retries while tailscaled is still starting).
	for {
		_, err := hostdOwnerControl(settleCtx, operation)
		if err == nil {
			break
		}
		if errors.Is(err, errNoHostd) {
			return err
		}
		select {
		case <-settleCtx.Done():
			return fmt.Errorf("ask the Paperboat machine service to %s: %w", map[bool]string{true: "stop", false: "start"}[stopped], err)
		case <-time.After(ownerPollInterval):
		}
	}
	var lastErr error
	for {
		state, err := hostdOwnerControl(settleCtx, hostdproto.OwnerState)
		if err == nil && state == stopped {
			return nil
		}
		lastErr = err
		select {
		case <-settleCtx.Done():
			if lastErr == nil {
				lastErr = settleCtx.Err()
			}
			return fmt.Errorf("the Paperboat machine service did not finish restarting: %w", lastErr)
		case <-time.After(ownerPollInterval):
		}
	}
}

// Seams for tests of the service commands.
var (
	setOwnerStopped = setHostdOwnerStopped
	ownerStoppedNow = OwnerStopped
)

// StopForNewSignIn stops the running user daemon after a sign-in changed the account or session for the same
// config: the daemon binds its managed SSH identity (key file, agent, session) at start, so a running one kept
// the previous account's key and `pb ssh doctor` said "managed key not ready". The caller starts it again.
// No installed service is not an error.
func StopForNewSignIn(ctx context.Context) error {
	executable, err := executableForService()
	if err != nil {
		return err
	}
	if err := stopDaemonService(ctx, executable); err != nil {
		if errors.Is(err, localdaemon.ErrServiceNotInstalled) {
			return nil
		}
		return err
	}
	return awaitDaemonStopped(ctx, executable)
}
