package runtime

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/cli/internal/privatetunnelproxy"
)

func newPlatformPrivatePAC(stateRoot string) (privatetunnelproxy.PACConfigurator, error) {
	return privateproxyconfig.NewPlatformManager(stateRoot)
}

var nothingToSet = privateproxyconfig.NothingToSet
