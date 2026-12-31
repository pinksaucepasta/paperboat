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
	if err := leaveRoot(record); err != nil {
		return err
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

// leaveRoot gives this process the login user's groups, gid and uid, in that order, so root cannot be regained.
func leaveRoot(record Install) error {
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
	return nil
}

// startAsVariable names the account a pb that paperboatd started as root becomes at once: "uid:gid:name".
const startAsVariable = "PAPERBOAT_START_AS"

// StartAs is the environment entry that has a pb started as root become this account (StartAsLoginUser), or "" when a
// syscall.Credential can carry all its groups. Only a Mac account in more than 16 groups needs it: setgroups(2) there
// takes no more, and initgroups(3) cannot run between fork and exec.
func StartAs(uid, gid uint32, name string, groups []uint32) string {
	if len(groups) <= maxCredentialGroups {
		return ""
	}
	return fmt.Sprintf("%s=%d:%d:%s", startAsVariable, uid, gid, name)
}

// StartAsLoginUser is a pb's first step: started as root with StartAs, it leaves root and starts again as that account
// in its home (same process id and open files; macOS marks a process that changed its uid until it does). Otherwise it
// does nothing.
func StartAsLoginUser() error {
	value := os.Getenv(startAsVariable)
	if value == "" || os.Geteuid() != 0 {
		return nil
	}
	parts := strings.SplitN(value, ":", 3)
	if len(parts) != 3 || parts[2] == "" {
		return errors.New("the account to start as is not valid")
	}
	uid, uidErr := strconv.ParseUint(parts[0], 10, 31)
	gid, gidErr := strconv.ParseUint(parts[1], 10, 31)
	if err := errors.Join(uidErr, gidErr); err != nil || uid == 0 {
		return errors.Join(errors.New("the account to start as is not valid"), err)
	}
	if err := leaveRoot(Install{LoginUser: parts[2], UID: int(uid), GID: int(gid)}); err != nil {
		return err
	}
	if err := os.Chdir(os.Getenv("HOME")); err != nil {
		return fmt.Errorf("pb could not enter the home folder of %s: %w", parts[2], err)
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.Unsetenv(startAsVariable); err != nil {
		return err
	}
	return syscall.Exec(executable, os.Args, os.Environ())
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
