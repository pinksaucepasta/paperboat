package hostinstall

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

// PreparedUpdateHooks carries the verified signed deployment policy around
// native replacement. Prepare follows workload admission and precedes service
// stops; Validate runs after native readiness and before source metadata commit.
type PreparedUpdateHooks struct {
	// Drain runs right before the machine guard restarts: it hands the routing daemon over (stops it gracefully)
	// so the old daemon is not left talking to a restarting guard (canaries 2026-12-07: broken_pipe, exit 1).
	// Best effort: an update whose daemon could not be drained proceeds as before.
	Drain func(context.Context)
	// Stage runs after verified binary promotion, before workload admission pauses.
	Stage        func(context.Context) error
	DrainTimeout time.Duration
	Prepare      func(context.Context) error
	Validate     func(context.Context) error
	// AuthorizeRestore is used by the Windows native owner only; Linux and macOS restore the running baseline ungated.
	AuthorizeRestore func(context.Context, installsource.Source, string) error
	// Bind builds Stage and Validate from the request the installation really runs with. A supplied
	// offline bundle has no source until the privileged helper has verified it, so the caller cannot know
	// the target version when it builds the hooks.
	Bind func(Request) (drain func(context.Context), stage, validate func(context.Context) error)
}

// bound returns the hooks with Stage and Validate built for the resolved request.
func (h PreparedUpdateHooks) bound(request Request) PreparedUpdateHooks {
	if h.Bind != nil {
		h.Drain, h.Stage, h.Validate = h.Bind(request)
	}
	return h
}
