package main

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// An elevated administrator who is not the login user used to write config and credentials under user\ with its
// own SID, which locked the login user's pb out of them (win-diff-2 W2-2). It is refused by name for every command
// that uses the login user's state; the login user's own elevated terminal and the exempt commands still run.
func TestElevatedOtherAccountIsRefused(t *testing.T) {
	originalPrivileged, originalRead, originalSID := privileged, readInstall, currentAccountSID
	t.Cleanup(func() { privileged, readInstall, currentAccountSID = originalPrivileged, originalRead, originalSID })
	t.Setenv("PB_RECIPE", "")
	privileged = func() bool { return true }
	readInstall = func() (statedir.Install, error) {
		return statedir.Install{LoginUser: "alice", SID: "S-1-5-21-1-2-3-1001", UID: -1, GID: -1}, nil
	}
	currentAccountSID = func() (string, error) { return "S-1-5-21-1-2-3-1002", nil } // another administrator
	for _, args := range [][]string{{"login"}, {"auth", "status"}, {"machine"}} {
		err := becomeLoginUserUnlessAdmin(args)
		if err == nil || !strings.Contains(err.Error(), "used by alice") {
			t.Errorf("another administrator ran pb %v: %v", args, err)
		}
	}
	for _, args := range [][]string{{"install"}, {"uninstall"}, {"doctor"}, {"version"}, {"service", "start"}, {"set", "--user", "bob"}} {
		if err := becomeLoginUserUnlessAdmin(args); err != nil {
			t.Errorf("another administrator was refused pb %v: %v", args, err)
		}
	}
	currentAccountSID = func() (string, error) { return "s-1-5-21-1-2-3-1001", nil } // the login user, elevated
	if err := becomeLoginUserUnlessAdmin([]string{"login"}); err != nil {
		t.Fatalf("the login user's elevated terminal was refused: %v", err)
	}
	readInstall = func() (statedir.Install, error) { return statedir.Install{}, statedir.ErrNotInstalled }
	currentAccountSID = func() (string, error) { return "S-1-5-21-1-2-3-1002", nil }
	if err := becomeLoginUserUnlessAdmin([]string{"login"}); err != nil {
		t.Fatalf("an administrator before install was refused: %v", err)
	}
}
