package runtime

import "github.com/pinksaucepasta/paperboat/cli/internal/privatetunnelproxy"

func newPlatformPrivatePAC(string) (privatetunnelproxy.PACConfigurator, error) {
	return machineGuardPAC(), nil
}
