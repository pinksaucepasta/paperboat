// Package rootupdate is paperboatd's self-update (P7). This file holds P2's stubs; L9 removes it at integration.
package rootupdate

import (
	"context"
	"encoding/json"
)

// Deps is what paperboatd gives the updater. TODO(l9-p7): P7 owns the real fields.
type Deps struct {
	// HostReady reports the host child's work socket answering.
	HostReady func(ctx context.Context) bool
	// Restart replaces the running paperboatd (supervisor.Platform.Restart: syscall.Exec on Unix).
	Restart func(ctx context.Context) error
}

// Run checks for, verifies and applies releases until ctx ends. TODO(l9-p7).
func Run(ctx context.Context, deps Deps) error { <-ctx.Done(); return nil }

// Now checks for the signed release now and applies it. TODO(l9-p7).
func Now(ctx context.Context) (json.RawMessage, error) { return json.RawMessage(`{}`), nil }

// State is the last update result with the current and previous version. TODO(l9-p7).
func State() (json.RawMessage, error) { return json.RawMessage(`{}`), nil }

// ConfirmOrRollback, with an update pending, waits for ready and rolls back on failure. TODO(l9-p7).
func ConfirmOrRollback(ctx context.Context, ready func(ctx context.Context) bool) error { return nil }
