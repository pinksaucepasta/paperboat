package supervisor

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// SSHKeys is P2's supervisor/sshkeys.go, copied so P6 compiles on its own branch; removed at integration.
type SSHKeys interface {
	ReconcileSSHAuthorizedKeys(ctx context.Context, args adminapi.SSHAuthorizedKeysArgs) (changed bool, err error)
}
