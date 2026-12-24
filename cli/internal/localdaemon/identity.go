package localdaemon

import (
	"context"
	"errors"
	"io/fs"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// localIdentity answers GET /v1/local/identity for paperboatd (update cohorts and eligibility): the enrolled machine
// from this host child's own state (statedir.RuntimeDir), whether the computer is signed in and whether a sessions
// owner serves (paperboatd never looks at the sessions child itself, AMENDMENT 1 B10).
func localIdentity(inventory *Inventory) func(context.Context) (localapi.LocalIdentity, error) {
	return func(ctx context.Context) (localapi.LocalIdentity, error) {
		identity, err := enrollment.LoadRuntimeIdentityForRenewal(statedir.RuntimeDir(), serverclock.Now().UTC())
		if err != nil {
			return localapi.LocalIdentity{Registered: !errors.Is(err, fs.ErrNotExist), Sessions: sessionowner.SessionsServing()}, nil // not usable, not signed in
		}
		return localapi.LocalIdentity{MachineID: identity.MachineID, Registered: true, SignedIn: !inventory.SignedOut(ctx), Sessions: sessionowner.SessionsServing()}, nil
	}
}
