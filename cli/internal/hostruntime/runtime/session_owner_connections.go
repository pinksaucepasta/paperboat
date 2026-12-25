//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"

	runtimeconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
)

// StartSessionsOwner starts `pb daemon __sessions` for this build, detached, as this (login) user. The host child
// sets it; a second copy exits on its own per-version lock. paperboatd also runs it at every start (contract B10).
var StartSessionsOwner func(context.Context) error

// sessionsStartLimit bounds the wait for a sessions owner to publish its endpoint.
const sessionsStartLimit = 30 * time.Second

// productionSessionOwners connects to the login user's session owners (contract C13): the owner of this build holds
// new terminals; owners of older builds still in the catalog keep theirs until their last one ends.
func productionSessionOwners(ctx context.Context, cfg runtimeconfig.Config, _ func(string) string) (*sessionowner.Connections, error) {
	resources := cfg.Resources
	if resources == (runtimeconfig.ResourceLimits{}) {
		resources = runtimeconfig.DefaultResources
	}
	_, source, err := installsource.Current()
	if err != nil {
		return nil, err
	}
	generation, err := sessionowner.VersionGeneration(source.SHA256)
	if err != nil {
		return nil, err
	}
	start := func(ctx context.Context, wanted string) error {
		if wanted != generation {
			// An owner of another build is not started again: its build may be gone, and its terminals with it.
			return session.ErrOwnerUnavailable
		}
		if StartSessionsOwner == nil {
			return errors.New("no sessions process starter: hostd runs only inside pb daemon __host")
		}
		waitCtx, cancel := context.WithTimeout(ctx, sessionsStartLimit)
		defer cancel()
		if err := StartSessionsOwner(waitCtx); err != nil {
			return err
		}
		return sessionowner.WaitSessions(waitCtx, generation)
	}
	active, err := sessionowner.Read(sessionowner.SessionsDescriptorPath(generation))
	if errors.Is(err, fs.ErrNotExist) {
		if err = start(ctx, generation); err == nil {
			active, err = sessionowner.Read(sessionowner.SessionsDescriptorPath(generation))
		}
	}
	if err != nil {
		return nil, fmt.Errorf("the Paperboat sessions process for this version is not running; run `pb doctor --repair`, or `pb install` again if that does not help: %w", err)
	}
	if active.RuntimeRoot != cfg.StateRoot {
		return nil, sessionowner.ErrInvalid
	}
	if err := validateIndependentAccount(active); err != nil {
		return nil, err
	}
	catalogRoot := sessionowner.SessionsCatalogRoot()
	catalog := sessionowner.Catalog{Root: catalogRoot, OwnerSID: active.OwnerSID, Maximum: resources.MaxSessions + 1}
	return sessionowner.NewConnections(ctx, catalog, active, start, resources.MaxSessions)
}
