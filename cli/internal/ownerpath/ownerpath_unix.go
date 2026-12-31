//go:build !windows

// Package ownerpath checks that no other account can replace a private directory through one of its ancestors.
package ownerpath

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// CheckAncestors reports an error unless every ancestor of dir is a directory owned by uid or root that no other
// account can write to (a root-owned sticky directory such as /tmp, group write by the owner's private group, or
// group write on a root-owned directory whose group is root-only (RootOnlyGroup: macOS /private/var/run) is fine). A symlink owned by uid or root (macOS
// /var and /tmp) is accepted when its resolved path passes the same check. dir itself is the caller's to check.
// Prior art: daemonrpc's cleanup walk and machineguard protectedDirectoryPath.
func CheckAncestors(dir string, uid int) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return errors.New("private directory path must be absolute and clean")
	}
	return checkChain(filepath.Dir(dir), uid, true)
}

func checkChain(path string, uid int, followLinks bool) error {
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("%s: owner unavailable", current)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			resolved, err := filepath.EvalSymlinks(current)
			if !followLinks || (int(stat.Uid) != uid && stat.Uid != 0) || err != nil {
				return errors.Join(fmt.Errorf("%s is a link another account controls", current), err)
			}
			if err := checkChain(resolved, uid, false); err != nil {
				return err
			}
		} else if !trusted(info, stat, uid) && !(uid == os.Geteuid() && ContainerVolume(current)) {
			return fmt.Errorf("%s can be changed by another account (owner %d, mode %s): %w", current, stat.Uid, info.Mode(), ErrChangeableByOthers)
		}
		if filepath.Dir(current) == current {
			return nil
		}
	}
}

func trusted(info os.FileInfo, stat *syscall.Stat_t, uid int) bool {
	if !info.IsDir() || (int(stat.Uid) != uid && stat.Uid != 0) {
		return false
	}
	if stat.Uid == 0 && info.Mode()&os.ModeSticky != 0 {
		return true
	}
	perm := info.Mode().Perm()
	return perm&0o002 == 0 && (perm&0o020 == 0 || stat.Uid == 0 && RootOnlyGroup(stat.Gid) || privateGroup(stat))
}

// userMode is usermode.Enabled; a variable for tests.
var userMode = usermode.Enabled

// ContainerVolume reports a volume the container runtime mounted for a container without root: a mount point root owns.
// Kubernetes makes them so for a runAsNonRoot pod (emptyDir and fsGroup: root, group or world writable, not sticky),
// and no process in the pod can change that. This is a decision to trust whoever can write the volume, not a
// protection from them: they can swap a whole directory in it, also right after a check. What stays closed to them is
// what is inside Paperboat's own directories (its user's, mode 0700: statedir.Ensure).
func ContainerVolume(path string) bool {
	if !userMode() {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == 0 && containerMount(path)
}

// The system's account files; variables for tests.
var groupFile, passwdFile = "/etc/group", "/etc/passwd"

// privateGroup reports a directory whose group is its owner's own user-private group (named after the owner,
// as useradd's USERGROUPS_ENAB makes it) with nobody else in it, so group write under umask 002 grants no one else.
// Prior art: Debian's OpenSSH user-group-modes patch, which reads the members the same way. A group that is not in
// /etc/group (macOS makes no private groups) is not known to be private.
func privateGroup(stat *syscall.Stat_t) bool {
	if stat.Uid == 0 {
		return false
	}
	owner, err := user.LookupId(strconv.FormatUint(uint64(stat.Uid), 10))
	if err != nil {
		return false
	}
	groups, groupErr := os.ReadFile(groupFile)
	accounts, accountErr := os.ReadFile(passwdFile)
	return groupErr == nil && accountErr == nil && onlyOwnerInGroup(string(groups), string(accounts), owner.Username, stat.Uid, stat.Gid)
}

// onlyOwnerInGroup reads group(5) and passwd(5): gid is the group named after owner, lists nobody but owner and root,
// and is no other account's primary group.
func onlyOwnerInGroup(groups, accounts, owner string, uid, gid uint32) bool {
	id, named := strconv.FormatUint(uint64(gid), 10), false
	for line := range strings.Lines(groups) {
		fields := strings.Split(strings.TrimSpace(line), ":") // name:password:gid:members
		if len(fields) != 4 || fields[2] != id {
			continue
		}
		named = named || fields[0] == owner
		for member := range strings.SplitSeq(fields[3], ",") {
			if member = strings.TrimSpace(member); member != "" && member != owner && member != "root" {
				return false
			}
		}
	}
	for line := range strings.Lines(accounts) {
		fields := strings.Split(line, ":") // name:password:uid:gid:...
		if len(fields) > 3 && fields[3] == id && fields[2] != strconv.FormatUint(uint64(uid), 10) && fields[2] != "0" {
			return false
		}
	}
	return named
}
