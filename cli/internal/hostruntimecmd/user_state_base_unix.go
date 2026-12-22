//go:build linux || darwin

package hostruntimecmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/ownerpath"
)

// checkUserStateBases refuses a user-mode start whose XDG_STATE_HOME or XDG_RUNTIME_DIR another account could
// redirect: the state (statedir.Base) and the sockets (usermode.RuntimeDir) are created inside them, so a link or
// another account's directory (a shared /tmp) would put them where someone else decides, as tailscaled refuses a
// state directory it does not own.
func checkUserStateBases(environ func(string) string) error {
	for _, key := range []string{"XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
		base := environ(key)
		if !filepath.IsAbs(base) {
			continue
		}
		base = filepath.Clean(base) // "link/" would make Lstat follow the link
		if err := checkUserStateBase(base); err != nil {
			return paperboatdRefusal(fmt.Sprintf("%s %s is not a directory only this user controls (%v); point it at one, or unset it", key, base, err))
		}
	}
	if home := environ("HOME"); !filepath.IsAbs(environ("XDG_STATE_HOME")) && filepath.IsAbs(home) {
		return checkHomeStateOwner(home)
	}
	return nil
}

// checkHomeStateOwner refuses a ~/.local or ~/.local/state (statedir.Base's parent without XDG_STATE_HOME) of another
// account: it could swap the state in it. The home itself may be root's and writable by all, as images make it for
// `--user N`, and this user's own links are fine.
func checkHomeStateOwner(home string) error {
	for _, path := range []string{filepath.Join(home, ".local"), filepath.Join(home, ".local", "state")} {
		for _, stat := range []func(string) (os.FileInfo, error){os.Lstat, os.Stat} {
			info, err := stat(path)
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			if err != nil {
				return err
			}
			if owner, ok := info.Sys().(*syscall.Stat_t); !ok || owner.Uid != uint32(os.Geteuid()) && owner.Uid != 0 {
				return paperboatdRefusal(fmt.Sprintf("%s belongs to another account, which could replace Paperboat's state in it; give it to user id %d (chown), or set XDG_STATE_HOME to a directory of that user", path, os.Geteuid()))
			}
		}
	}
	return nil
}

// checkUserStateBase: an existing base must be a real directory this user owns, or a container volume; a base not created yet is created
// in its deepest existing ancestor, which must be a real directory (not a link). Above that, ownerpath.CheckAncestors
// decides: owned by this user or root, writable by no other account.
func checkUserStateBase(base string) error {
	existing, missing := base, ""
	info, err := os.Lstat(existing)
	for errors.Is(err, os.ErrNotExist) && filepath.Dir(existing) != existing {
		existing, missing = filepath.Dir(existing), existing
		info, err = os.Lstat(existing)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is a link or not a directory", existing)
	}
	if missing != "" {
		return ownerpath.CheckAncestors(missing, os.Geteuid()) // checks existing and everything above it
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Geteuid()) {
		if ownerpath.ContainerVolume(base) {
			return ownerpath.CheckAncestors(base, os.Geteuid())
		}
		return fmt.Errorf("%s belongs to another account", base)
	}
	return ownerpath.CheckAncestors(base, os.Geteuid())
}
