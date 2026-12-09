//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	runtimeconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
)

func productionSessionOwners(ctx context.Context, cfg runtimeconfig.Config, environ func(string) string) (*sessionowner.Connections, error) {
	resources := cfg.Resources
	if resources == (runtimeconfig.ResourceLimits{}) {
		resources = runtimeconfig.DefaultResources
	}
	// One sessions child holds every terminal (pb daemon __sessions, started by paperboatd); it survives restarts and
	// updates, so it may run an older build than this host child: it is found by its fixed name, not this binary's.
	catalogRoot := sessionowner.SessionsCatalogRoot()
	active, err := sessionowner.Read(sessionowner.SessionsDescriptorPath())
	if errors.Is(err, fs.ErrNotExist) {
		// paperboatd starts the sessions child before the host child; wait for it like a restart would.
		waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err = sessionowner.WaitSessions(waitCtx, sessionowner.SessionsGeneration)
		cancel()
		if err == nil {
			active, err = sessionowner.Read(sessionowner.SessionsDescriptorPath())
		}
	}
	if err != nil {
		return nil, fmt.Errorf("the Paperboat sessions process is not running: %w", err)
	}
	if active.RuntimeRoot != cfg.StateRoot {
		return nil, sessionowner.ErrInvalid
	}
	if err := validateIndependentAccount(active); err != nil {
		return nil, err
	}
	catalog := sessionowner.Catalog{Root: catalogRoot, ConfigRoot: filepath.Dir(catalogRoot), User: "enrolled", Group: "enrolled", OwnerSID: active.OwnerSID, Maximum: resources.MaxSessions + 1}
	return sessionowner.NewConnections(ctx, catalog, active, sessionowner.WaitSessions, resources.MaxSessions)
}
