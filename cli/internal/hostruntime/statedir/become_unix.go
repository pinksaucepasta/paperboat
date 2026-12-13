//go:build linux || darwin

package statedir

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/adrg/xdg"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// BecomeLoginUser makes a root CLI (sudo pb X) continue as the recorded login user: supplementary groups, gid and
// uid from the install record (in that order, so root cannot be regained), then HOME, USER and LOGNAME from the
// record, the caller's SUDO_* and XDG_* variables dropped. It is not a re-exec: `sudo pb X` then does exactly what
// `pb X` does as the login user, so nothing root writes ends up in user/ owned by root. It does nothing when the
// process is not root, in user mode, without an install record, or when the login user is root. Admin commands
// (install, uninstall, set --user, update, daemon, an elevated pair with a pbr_ token) do not call it.
func BecomeLoginUser() error {
	if os.Geteuid() != 0 || usermode.Enabled() {
		return nil
	}
	record, err := ReadInstall()
	if errors.Is(err, ErrNotInstalled) {
		return nil
	}
	if err != nil {
		return err
	}
	if record.UID == 0 {
		return nil
	}
	if record.UID < 0 || record.GID < 0 {
		return fmt.Errorf("the install record has no account id for %s", record.LoginUser)
	}
	if err := setLoginGroups(record); err != nil {
		return fmt.Errorf("pb could not take the groups of %s: %w", record.LoginUser, err)
	}
	if err := syscall.Setgid(record.GID); err != nil {
		return fmt.Errorf("pb could not take the group of %s: %w", record.LoginUser, err)
	}
	if err := syscall.Setuid(record.UID); err != nil {
		return fmt.Errorf("pb could not continue as %s: %w", record.LoginUser, err)
	}
	if os.Geteuid() == 0 || os.Getuid() == 0 {
		return fmt.Errorf("pb could not leave root to continue as %s", record.LoginUser)
	}
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); rootVariable(name) {
			_ = os.Unsetenv(name)
		}
	}
	home := record.Home
	if !filepath.IsAbs(home) {
		if account, err := user.LookupId(strconv.Itoa(record.UID)); err == nil && filepath.IsAbs(account.HomeDir) {
			home = account.HomeDir
		}
	}
	if filepath.IsAbs(home) {
		_ = os.Setenv("HOME", home)
	}
	_ = os.Setenv("USER", record.LoginUser)
	_ = os.Setenv("LOGNAME", record.LoginUser)
	xdg.Reload()
	return nil
}

// rootVariable names what the root caller's environment must not hand the login user: sudo's own variables, root's
// session (XDG_*, agents, D-Bus, Kerberos) and every Paperboat override (PAPERBOAT_*, PB_*), which UserOverride
// honours again once the process is no longer privileged.
func rootVariable(name string) bool {
	for _, prefix := range []string{"SUDO_", "XDG_", "PAPERBOAT_", "PB_", "SYSTEMD_"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	switch name {
	case "SSH_AUTH_SOCK", "SSH_AGENT_PID", "GPG_AGENT_INFO", "KRB5CCNAME", "DBUS_SESSION_BUS_ADDRESS", "MAIL":
		return true
	}
	return false
}

// accountGroupIDs and idGroups are the test seams for supplementaryGroups: the account's
// group ids from the system user database and the `id -G` fallback output.
var accountGroupIDs = func(uid string) ([]string, error) {
	account, err := user.LookupId(uid)
	if err != nil {
		return nil, err
	}
	return account.GroupIds()
}

var idGroups = func(uid int) ([]byte, error) {
	return exec.Command("/usr/bin/id", "-G", strconv.Itoa(uid)).Output()
}

// CredentialGroups is the group list for a child's syscall.Credential: gid first, then the account's other groups,
// at most maxCredentialGroups. macOS's setgroups(2) refuses more than 16 with EINVAL, which fails the whole
// fork/exec; tailscale cuts the list the same way (ssh/tailssh/fwdchild.go fwdCredGroups). Returns a new slice.
func CredentialGroups(gid uint32, groups []uint32) []uint32 {
	result := []uint32{gid}
	for _, group := range groups {
		if group != gid && len(result) < maxCredentialGroups {
			result = append(result, group)
		}
	}
	return result
}

// supplementaryGroups is the login user's group list (initgroups): the primary group plus every group naming the
// account. A CGO-less macOS build cannot read Directory Services, so it asks id(1).
func supplementaryGroups(record Install) []int {
	seen := map[int]bool{record.GID: true}
	groups := []int{record.GID}
	add := func(value string) {
		if id, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && id >= 0 && !seen[id] {
			seen[id] = true
			groups = append(groups, id)
		}
	}
	if ids, err := accountGroupIDs(strconv.Itoa(record.UID)); err == nil {
		for _, id := range ids {
			add(id)
		}
	}
	if len(groups) == 1 {
		if output, err := idGroups(record.UID); err == nil { // other-os: CGO-less macOS cannot list groups
			for _, id := range strings.Fields(string(output)) {
				add(id)
			}
		}
	}
	return groups
}
