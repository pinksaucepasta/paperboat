//go:build windows

package hostruntimecmd

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// An installation is for one account: another administrator's elevated pb install (or pair) is refused with the
// account it is for, the login user's own elevated run goes on (SID compared without case), and a computer without
// Paperboat takes anyone. The caller's SID comes from its token, so elevation changes nothing here.
func TestInstallIsRefusedForAnotherAccount(t *testing.T) {
	const alice, bob = "S-1-5-21-1111111111-2222222222-3333333333-1001", "S-1-5-21-1111111111-2222222222-3333333333-1002"
	previous := windowsReadInstall
	t.Cleanup(func() { windowsReadInstall = previous })
	windowsReadInstall = func() (statedir.Install, error) {
		return statedir.Install{LoginUser: `PC\alice`, SID: alice}, nil
	}
	err := checkInstallAccount(bob)
	if err == nil || !strings.Contains(err.Error(), `installed for PC\alice; run this as that account`) {
		t.Fatalf("bob's install: %v", err)
	}
	for _, sid := range []string{alice, strings.ToLower(alice)} {
		if err := checkInstallAccount(sid); err != nil {
			t.Fatalf("alice's install (%s): %v", sid, err)
		}
	}
	windowsReadInstall = func() (statedir.Install, error) { return statedir.Install{}, statedir.ErrNotInstalled }
	if err := checkInstallAccount(bob); err != nil {
		t.Fatalf("install on a computer without Paperboat: %v", err)
	}
}
