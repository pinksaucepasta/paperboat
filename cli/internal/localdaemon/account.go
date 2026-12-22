package localdaemon

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// AccountInventorySource also gives the account for the snapshot, after the refresh's machine list and reconcile: the
// menu bar app reads it from the daemon and never asks the server itself (as Tailscale's systray reads only LocalAPI,
// ~/ref/tailscale/client/systray/systray.go: menu.lc.Status, ProfileStatus, WatchIPNBus).
type AccountInventorySource interface {
	// ReadAccount returns nil, nil when no local client wants the account (or nothing was read yet). readInbox reads the
	// Team Inbox counts again; without it the last ones are kept.
	ReadAccount(ctx context.Context, readInbox bool) (*localapi.AccountStatus, error)
}

// ReadAccount is s.Account's answer; without one there is no account to show.
func (s AuthenticatedMachineSource) ReadAccount(ctx context.Context, readInbox bool) (*localapi.AccountStatus, error) {
	if s.Account == nil {
		return nil, nil
	}
	return s.Account(ctx, readInbox)
}
