// Package rootupdate is paperboatd's self-update (P7). This file mirrors P7's signatures on origin/l9/p7 so P2
// compiles; L9 removes it at integration.
package rootupdate

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
)

// Deps is the subset of P7's Deps that paperboatd sets.
type Deps struct {
	MachineID    func(context.Context) (string, error)
	Eligible     func(context.Context) bool
	LoginUserSID string
	Restart      func(context.Context) error
	// BeforeRestart runs right before every Restart (the machine guard's fail-closed, Fable D1).
	BeforeRestart func()
	// Paused: the host child is down on purpose; the stability window stands still (P7 e9558873ee).
	Paused func() bool
}

var ErrRolledBack = errors.New("the update failed its health check and the previous version was restored")

func Run(ctx context.Context, deps Deps) error                                      { <-ctx.Done(); return nil }
func Now(ctx context.Context) (json.RawMessage, error)                              { return json.RawMessage(`{}`), nil }
func State() (json.RawMessage, error)                                               { return json.RawMessage(`{}`), nil }
func ConfirmOrRollback(ctx context.Context, ready func(context.Context) bool) error { return nil }
func EarlyStart(ctx context.Context, restart func(context.Context) error, beforeRestart func()) error {
	return nil
}
func SetChannel(channel string) error { return nil }

func LoadSettings(automaticDefault bool) (autoupdate.Preferences, error) {
	return autoupdate.DefaultPreferences(automaticDefault), nil
}
func SaveSettings(settings autoupdate.Preferences) error { return nil }

// ApplySupplied mirrors P7's coming update-from entry (L9 brief): verify and install the release file an
// administrator named, exactly as a downloaded release.
func ApplySupplied(ctx context.Context, path string, force bool) (json.RawMessage, error) {
	return nil, errors.New("rootupdate.ApplySupplied: TODO(l9-p7)")
}
