//go:build darwin || linux || windows

package runtime

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
)

// Managed SSH refusals of an admitted stream are typed flow denials; other failures are not access refusals.
func TestSSHDenialNamesLoginAndRevokedRefusals(t *testing.T) {
	for err, want := range map[error]string{
		managedssh.ErrSSHLoginNotAllowed:                             "login_not_allowed",
		managedssh.ErrSSHAccessRevoked:                               "revoked",
		errors.Join(errors.New("x"), managedssh.ErrSSHAccessRevoked): "revoked",
		managedssh.ErrSSHHostStale:                                   "unavailable",
		managedssh.ErrSSHSessionsOpen:                                "",
		nil:                                                          "",
	} {
		if got := sshDenial(err); got != want {
			t.Errorf("sshDenial(%v) = %q, want %q", err, got, want)
		}
	}
}
