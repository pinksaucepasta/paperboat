//go:build linux

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
)

// procRoot is a variable so tests use a fake process table.
var procRoot = "/proc"

// containerRootGuard refuses commands root cannot run in a container whose Paperboat service runs as another
// user: there is no local daemon for root, so a sign-in or send would half-complete and an Inbox read finds no
// registration. The message names the service user so the caller re-runs pb as it (docker exec -u).
//   - Foreground container (service account owns the enrolled runtime): pb login and pb send. A send is made by a
//     signed-in user with their own daemon; in the container that user is the runtime user, whose daemon runs
//     detached (no systemd). Root's pb inbox reads the container's registration and keeps working.
//   - --user container (pb daemon --foreground runs as a non-root uid, its state in that user's home): also pb inbox.
func containerRootGuard(command *cobra.Command) error {
	if runtimeEUID() != 0 || os.Getenv("PAPERBOAT_RUNTIME_STATE_ROOT") != "" {
		return nil
	}
	path := strings.Fields(command.CommandPath())
	if len(path) < 2 {
		return nil
	}
	name := path[1]
	if name != "login" && name != "send" && name != "inbox" {
		return nil
	}
	own, err := runtimeStateRootOwnRegistration()
	if err != nil || own {
		return nil
	}
	if uid, ok := foregroundRuntimeOwner(); ok {
		if name == "inbox" {
			return nil // root reads the Inbox through the foreground daemon's registration (runtimeStateRoot)
		}
		return foregroundLoginError(uid)
	}
	if uid, ok := userModeDaemonUID(); ok {
		return serviceUserError(uid)
	}
	return nil
}

func runtimeStateRootOwnRegistration() (bool, error) {
	root, foreground, err := runtimeStateRoot()
	if err != nil {
		return false, err
	}
	return !foreground && regularFileExists(filepath.Join(root, "machine-registration.json")), nil
}

// foregroundRuntimeOwner is the non-root owner of the foreground daemon's enrolled runtime state.
func foregroundRuntimeOwner() (uint32, bool) {
	shared := foregroundRuntimeRoot()
	if shared == "" || !regularFileExists(filepath.Join(shared, "machine-registration.json")) {
		return 0, false
	}
	info, err := os.Lstat(shared)
	if err != nil {
		return 0, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid == 0 {
		return 0, false
	}
	return stat.Uid, true
}

// userModeDaemonUID finds a `pb daemon --foreground` process running as a non-root uid.
func userModeDaemonUID() (uint32, bool) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return 0, false
	}
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join(procRoot, entry.Name(), "cmdline"))
		if err != nil || len(cmdline) > 4096 {
			continue
		}
		args := strings.Split(string(bytes.TrimRight(cmdline, "\x00")), "\x00")
		if len(args) < 3 || filepath.Base(args[0]) != "pb" || args[1] != "daemon" || !containsArg(args[2:], "--foreground") {
			continue
		}
		if uid, ok := procRealUID(filepath.Join(procRoot, entry.Name(), "status")); ok && uid != 0 {
			return uid, true
		}
	}
	return 0, false
}

func containsArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func procRealUID(path string) (uint32, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "Uid:"); ok {
			fields := strings.Fields(rest)
			if len(fields) == 0 {
				return 0, false
			}
			uid, err := strconv.ParseUint(fields[0], 10, 32)
			return uint32(uid), err == nil
		}
	}
	return 0, false
}

func serviceUserError(uid uint32) error {
	id := strconv.FormatUint(uint64(uid), 10)
	who, target := serviceUserName(uid)
	message := fmt.Sprintf("Paperboat's service on this machine runs as user %s, not root. Run pb as that user, for example `docker exec -u %s <container> pb ...`.", who, target)
	return usageError{err: fmt.Errorf("container root guard: service uid %s", id), publicMessage: message}
}

func foregroundLoginError(uid uint32) error {
	_, target := serviceUserName(uid)
	message := fmt.Sprintf("Root cannot sign in or send in this container. It is reached from your other machines with pb exec, pb ssh and pb send. To use pb inside it, run it as the service user %s: `docker exec -u %s -e HOME=/workspace <container> pb send ...`.", target, target)
	return usageError{err: fmt.Errorf("container root guard: foreground login, service uid %d", uid), publicMessage: message}
}

func serviceUserName(uid uint32) (who, target string) {
	id := strconv.FormatUint(uint64(uid), 10)
	if account, err := user.LookupId(id); err == nil && account.Username != "" {
		return account.Username + " (uid " + id + ")", account.Username
	}
	return "uid " + id, id
}

// ownedByUID reports whether path (not followed) is owned by uid.
func ownedByUID(path string, uid int) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && uid >= 0 && stat.Uid == uint32(uid)
}
