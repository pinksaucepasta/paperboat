package localdaemon

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// localIdentity answers GET /v1/local/identity for paperboatd (update cohorts and eligibility): the enrolled machine
// from this host child's own state (statedir.RuntimeDir) and whether the computer is signed in.
func localIdentity(inventory *Inventory) func(context.Context) (localapi.LocalIdentity, error) {
	return func(ctx context.Context) (localapi.LocalIdentity, error) {
		identity, err := enrollment.LoadRuntimeIdentityForRenewal(statedir.RuntimeDir(), serverclock.Now().UTC())
		if err != nil {
			return localapi.LocalIdentity{}, nil // not enrolled: no machine, not signed in
		}
		generation := uint64(max(identity.InstallationGeneration, 0))
		return localapi.LocalIdentity{MachineID: identity.MachineID, Generation: generation, SignedIn: !inventory.SignedOut(ctx)}, nil
	}
}
