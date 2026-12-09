package supervisor

import "context"

// SSHKeys is an optional Platform capability (Windows: PaperboatSshd's SYSTEM-only authorized keys). paperboatd
// type-asserts it for adminapi.OpSSHAuthorizedKeys and hands it only a set it verified (nil keys: trust no CA); a
// Platform without it answers unavailable.
type SSHKeys interface {
	ReconcileSSHAuthorizedKeys(ctx context.Context, keys []string, principal string, revoked []string) (changed bool, err error)
}
