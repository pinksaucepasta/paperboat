package managedssh

import (
	"context"
	"errors"
	"net"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// Three values of the bridge are fixed in production and replaced by tests: how the loopback sshd is dialed, how long a
// reset waits for the other direction, and which errors count as a reset. A bridge goroutine of an earlier test can still
// be running when the next test sets one, so every read and write goes through this lock (the race detector reported
// them as plain variables).
var seams struct {
	mu        sync.RWMutex
	dial      func(ctx context.Context, address string) (net.Conn, error)
	grace     time.Duration
	resets    []error
	setResets bool
}

const defaultResetGrace = 2 * time.Second

// dialSSHD opens the connection to the loopback sshd.
func dialSSHD(ctx context.Context, target LoopbackTarget) (net.Conn, error) {
	address := net.JoinHostPort(target.Host, strconv.Itoa(int(target.Port)))
	seams.mu.RLock()
	dial := seams.dial
	seams.mu.RUnlock()
	if dial != nil {
		return dial(ctx, address)
	}
	if !target.Source.Is4() || target.Host != "127.0.0.1" {
		return (&net.Dialer{}).DialContext(ctx, "tcp", address)
	}
	if target.sources == nil && runtime.GOOS != "darwin" {
		return (&net.Dialer{LocalAddr: &net.TCPAddr{IP: target.Source.AsSlice()}}).DialContext(ctx, "tcp", address)
	}
	if target.sources != nil {
		connect, err := target.sources.Socket(ctx, target.Source, target.Port)
		if err == nil {
			sourceMissingLogged.Store(false)
			return connect(ctx)
		}
		// A guard that answers but cannot do it ends the stream: sshd takes managed certificates only from the bridge's
		// addresses then (Host.BridgeOnly).
		if ctx.Err() != nil || target.sources.Available(ctx) {
			diagnosticlog.TryWarn("managed SSH refused a session: the machine guard could not give it its source address; run pb doctor", "source", target.Source.String(), "error", err)
			return nil, errors.Join(ErrSSHSourceUnavailable, err)
		}
	}
	// Without a guard the user shares 127.0.0.1's penalties instead of losing SSH, said once here and by pb doctor
	// (managed_ssh_sources).
	if !sourceMissingLogged.Swap(true) {
		diagnosticlog.TryWarn("managed SSH connects to sshd from 127.0.0.1: the machine guard, which gives each user a source address, does not answer, so one user's failed logins can block every user's managed SSH; run pb install again, then pb doctor", "source", target.Source.String())
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp", address)
}

// sourceMissingLogged: the missing guard was logged and has not answered since.
var sourceMissingLogged atomic.Bool

// resetGrace bounds how long a connection reset waits for the other direction to show a plain EOF.
func resetGrace() time.Duration {
	seams.mu.RLock()
	defer seams.mu.RUnlock()
	if seams.grace != 0 {
		return seams.grace
	}
	return defaultResetGrace
}

// resetErrors are the errors a connection reset may be: closeResets of the platform unless a test replaced them.
func resetErrors() []error {
	seams.mu.RLock()
	defer seams.mu.RUnlock()
	if seams.setResets {
		return seams.resets
	}
	return closeResets
}
