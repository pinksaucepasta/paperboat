//go:build darwin || linux

package runtime

import (
	"context"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"net/http"
	"os/user"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/availability"
	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
)

func initializeProductionManagedSSH(ctx context.Context, host *managedssh.Host, controlURL string, transport http.RoundTripper, registration runtimeidentity.Registration, identity managedSSHIdentitySource, caSets *managedSSHCASets, generation uint64, workerEpoch uint64, keyEvents *machineevents.Subscription) (Service, error) {
	return initializeProductionManagedSSHUnix(ctx, host, controlURL, transport, registration, identity, caSets, generation, workerEpoch, keyEvents)
}

func validatedMachineShell(path string) (string, error) { return validatedMachineShellUnix(path) }
func validateMachineWorkspace(path string) error        { return validateMachineWorkspaceUnix(path) }

func newProductionAvailabilityHostClient(timeout time.Duration) (*availability.HostClient, error) {
	return availability.NewHostClient("", timeout)
}

func cleanupProductionManagedSSH(ctx context.Context, registration runtimeidentity.Registration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	account, err := user.Lookup(registration.SSHUser)
	if err != nil {
		return ErrManagedSSHUnavailable
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		return ErrManagedSSHUnavailable
	}
	_, err = reconcilePlatformAuthorizedKeys(account.HomeDir, uint32(uid), nil)
	return err
}

// maxRuntimeListenerDescriptor bounds the inherited runtime listener's descriptor: hostd passes it as one of the
// worker's first extra files. The worker adopts it once (keepRuntimeListenerFile).
const (
	maxRuntimeListenerDescriptor = 16
	keepRuntimeListenerFile      = false
)
