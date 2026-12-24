package main

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

func TestAdminCommandsStayRoot(t *testing.T) {
	t.Setenv("PB_RECIPE", "")
	for _, c := range []struct {
		args []string
		root bool
	}{
		{[]string{"install"}, true},
		{[]string{"uninstall"}, true},
		{[]string{"update"}, true},
		{[]string{"daemon"}, true},
		{[]string{"daemon", "start"}, true},
		{[]string{"pair", "pbr_abc"}, true},
		{[]string{"pair"}, false},
		{[]string{"auth", "status"}, false},
		{[]string{"doctor"}, false},
		{[]string{"ls"}, false},
		{[]string{"reset"}, false},
		{[]string{}, false},
	} {
		if got := staysRoot(c.args); got != c.root {
			t.Errorf("staysRoot(%q) = %v, want %v", c.args, got, c.root)
		}
	}
	t.Setenv("PB_RECIPE", "pbr_abc")
	if !staysRoot([]string{"pair"}) {
		t.Error("pair with PB_RECIPE=pbr_… does not stay root")
	}
}

// Every administrator op is sent by a command that stays root under sudo. `sudo pb trust` became the login user, the
// service refused it as needing an administrator and printed "Run: sudo … pb trust" again, so it never worked.
func TestEveryAdministratorOpsCommandStaysRoot(t *testing.T) {
	t.Setenv("PB_RECIPE", "")
	commands := map[adminapi.Op][]string{
		adminapi.OpTrust:       {"trust"},
		adminapi.OpJoinVersion: {joinVersionCommandName, "2026.12.10.1"},
		adminapi.OpUninstall:   {"uninstall"},
		adminapi.OpUpdateFrom:  {"update", "--from", "/tmp/pb"},
		adminapi.OpSetUser:     {"set", "--user", "alice"},
		adminapi.OpRecipeBind:  {"pair", "pbr_abc"},
	}
	for op, role := range adminapi.Required {
		if role != adminapi.RoleAdmin {
			continue
		}
		args, ok := commands[op]
		if !ok {
			t.Errorf("administrator op %q has no command here: add the command that sends it", op)
			continue
		}
		if !staysRoot(args) {
			t.Errorf("staysRoot(%q) = false: `sudo pb %s` would run as the login user and be refused", args, strings.Join(args, " "))
		}
	}
}

// notInstalledRoot makes becomeLoginUserUnlessAdmin see a sudo run (SUDO_UID) on a computer with no install record.
func notInstalledRoot(t *testing.T) {
	originalPrivileged, originalRead := privileged, readInstall
	t.Cleanup(func() { privileged, readInstall = originalPrivileged, originalRead })
	privileged = func() bool { return true }
	readInstall = func() (statedir.Install, error) { return statedir.Install{}, statedir.ErrNotInstalled }
	t.Setenv("SUDO_UID", "4242")
	t.Setenv("PB_RECIPE", "")
}

// Before install there is no login user to become: `sudo pb X` is refused with the exact commands to run instead.
func TestSudoBeforeInstallIsRefused(t *testing.T) {
	notInstalledRoot(t)
	err := becomeLoginUserUnlessAdmin([]string{"auth", "status"})
	if err == nil || !strings.Contains(err.Error(), "`pb auth status` without sudo") || !strings.Contains(err.Error(), "first with `pb install`") {
		t.Fatalf("sudo pb status before install: %v", err)
	}
	if err := becomeLoginUserUnlessAdmin([]string{"machine"}); err == nil || !strings.Contains(err.Error(), "`sudo pb machine`") {
		t.Fatalf("sudo pb machine before install: %v", err)
	}
	t.Setenv("SUDO_UID", "")
	if err := becomeLoginUserUnlessAdmin([]string{"auth", "status"}); err != nil {
		t.Fatalf("a root login (no sudo) is not refused: %v", err)
	}
}

// Root's admin commands, and the few that write nothing into the caller's home, still run before install.
func TestSudoBeforeInstallKeepsAdminCommands(t *testing.T) {
	notInstalledRoot(t)
	for _, args := range [][]string{
		{"install"}, {"uninstall"}, {"doctor"}, {"daemon", "start"}, {"reset"}, {"set", "--user", "bob"}, {"pair", "pbr_abc"}, {"--version"},
	} {
		if err := becomeLoginUserUnlessAdmin(args); err != nil {
			t.Errorf("sudo pb %v before install: %v", args, err)
		}
	}
}
