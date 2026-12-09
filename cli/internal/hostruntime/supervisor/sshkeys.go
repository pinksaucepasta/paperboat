package supervisor

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// SSHKeys is an optional Platform capability (Windows: PaperboatSshd's SYSTEM-only authorized keys). paperboatd
// type-asserts it for adminapi.OpSSHAuthorizedKeys; a Platform without it answers unavailable.
type SSHKeys interface {
	ReconcileSSHAuthorizedKeys(ctx context.Context, args adminapi.SSHAuthorizedKeysArgs) (changed bool, err error)
}
