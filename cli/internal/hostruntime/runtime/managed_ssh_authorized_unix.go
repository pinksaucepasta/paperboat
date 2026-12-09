//go:build darwin || linux

package runtime

import "github.com/pinksaucepasta/paperboat/cli/internal/managedssh"

// reconcilePlatformAuthorizedKeys writes the verified set's CA lines (nil: none); the revoked list is enforced by the
// host bridge on Linux and macOS (every managed certificate is bound to its loopback connection), not by the system
// sshd.
func reconcilePlatformAuthorizedKeys(home string, ownerUID uint32, set *managedSSHCASet) (bool, error) {
	var keys []string
	var principal string
	if set != nil {
		keys, principal = set.Keys, set.Principal
	}
	result, err := managedssh.ReconcileAuthorizedKeys(home, ownerUID, keys, principal)
	return result.Changed, err
}
