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
	groups := supplementaryGroups(record)
	if err := syscall.Setgroups(groups); err != nil {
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
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "SUDO_") || strings.HasPrefix(name, "XDG_") {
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

// supplementaryGroups is the login user's group list (initgroups): the primary group plus every group naming the
// account. A CGO-less macOS build cannot read Directory Services, so it asks id(1). macOS setgroups takes at most
// 16 groups.
func supplementaryGroups(record Install) []int {
	seen := map[int]bool{record.GID: true}
	groups := []int{record.GID}
	add := func(value string) {
		if id, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && id >= 0 && !seen[id] {
			seen[id] = true
			groups = append(groups, id)
		}
	}
	if account, err := user.LookupId(strconv.Itoa(record.UID)); err == nil {
		if ids, err := account.GroupIds(); err == nil {
			for _, id := range ids {
				add(id)
			}
		}
	}
	if len(groups) == 1 {
		if output, err := exec.Command("/usr/bin/id", "-G", strconv.Itoa(record.UID)).Output(); err == nil { // other-os: CGO-less macOS cannot list groups
			for _, id := range strings.Fields(string(output)) {
				add(id)
			}
		}
	}
	if maxGroups := 16; isDarwin && len(groups) > maxGroups {
		groups = groups[:maxGroups]
	}
	return groups
}
