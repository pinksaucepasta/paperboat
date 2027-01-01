package runtime

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/cli/internal/privatetunnelproxy"
)

// linuxPAC sets the desktop's own proxy setting, and has the machine guard serve the browsers that read none.
type linuxPAC struct {
	*privateproxyconfig.Manager
	guard guardPAC
}

func newPlatformPrivatePAC(stateRoot string) (privatetunnelproxy.PACConfigurator, error) {
	guard := machineGuardPAC()
	manager, err := privateproxyconfig.NewLinuxManager(stateRoot, guard)
	if err != nil {
		return nil, err
	}
	return linuxPAC{manager, guard}, nil
}

// Release is for the hostd that takes over (guardPAC.Release).
func (p linuxPAC) Release(ctx context.Context) error { return p.guard.Release(ctx) }
