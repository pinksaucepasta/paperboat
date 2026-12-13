// Package usermode is the one switch for running Paperboat's machine service as an unprivileged user with no
// service manager (a container started with --user), the way tailscaled runs unprivileged in containers.
//
// Every custody check that requires a root-owned path asks TrustedOwner instead of comparing with 0. A root
// process never relaxes: TrustedOwner is uid == 0 for it whatever the environment says. Only a non-root process
// started in user mode also trusts paths owned by itself, which it could write anyway, so no check gets weaker
// for root installs.
package usermode

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
)

// UserSSHPort is the loopback port of a user-mode machine's own sshd: an unprivileged process cannot bind :22.
const UserSSHPort = 22022

// SSHHostKeyEnv names the directory of a user-mode sshd's host keys, set by the supervisor for its children.
const SSHHostKeyEnv = "PAPERBOAT_SSH_HOST_KEY_DIR"

// SSHPort is the managed SSH port this machine registers: 22, or UserSSHPort in user mode.
func SSHPort() uint16 {
	if Enabled() {
		return UserSSHPort
	}
	return 22
}

// SSHHostKeyDir is where sshd's host public keys are: /etc/ssh, or the user-mode sshd's own directory.
func SSHHostKeyDir() string {
	if dir := os.Getenv(SSHHostKeyEnv); Enabled() && filepath.IsAbs(dir) {
		return filepath.Clean(dir)
	}
	return "/etc/ssh"
}

// RuntimeDir is the parent of short-lived sockets: /run, or in user mode XDG_RUNTIME_DIR, else /tmp/paperboat-<uid>
// (a non-root user cannot write /run). Socket paths stay short: a Unix socket path is limited to 108 bytes.
func RuntimeDir() string {
	if !Enabled() {
		return "/run"
	}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(dir) {
		return filepath.Clean(dir)
	}
	return filepath.Join(os.TempDir(), "paperboat-"+strconv.Itoa(euid()))
}

// Env is set to "1" by pb daemon --foreground in user mode for itself and every child it starts.
const Env = "PAPERBOAT_USER_MODE"

// euid is a variable so tests choose the caller.
var euid = os.Geteuid

// supported: user mode is a Unix container mode (pb daemon --foreground). Windows has none: there os.Geteuid is
// always -1, so the variable alone would turn it on even for an elevated process (HKCU\Environment reaches a UAC
// rerun) and move the SYSTEM-only state under a folder the user controls.
const supported = runtime.GOOS != "windows"

// Enabled reports a non-root process running in user mode: declared by the supervisor (Env "1"; any other value
// declares it off), or, when Env is unset, inferred once per process (inferred).
func Enabled() bool {
	if !supported || euid() == 0 {
		return false
	}
	if declared, set := os.LookupEnv(Env); set {
		return declared == "1"
	}
	return inferred()
}

// LinuxSystemBase is where a Linux system install keeps its state (statedir.Base); user mode is inferred only
// while it does not exist.
const LinuxSystemBase = "/var/lib/paperboat"

// Seams for tests: where systemd's run directory and the system install are, whether this is a test binary (which
// never infers the mode, so a machine's own layout cannot change a test), and the cached answer.
var (
	systemdRunDir = "/run/systemd/system"
	systemBase    = LinuxSystemBase
	inTestBinary  = testing.Testing
	inferOnce     sync.Once
	inferredValue bool
)

// inferred is true on a Linux machine with no systemd and no system install (a container, `pb daemon start` as an
// ordinary user): the commands then find the user-mode paperboatd the way the supervisor declares it for its own
// children. It is decided once, so a system install made while a process runs never moves that process's state.
func inferred() bool {
	inferOnce.Do(func() {
		if runtime.GOOS != "linux" || inTestBinary() {
			return
		}
		_, noSystemd := os.Stat(systemdRunDir)
		_, noInstall := os.Lstat(systemBase)
		inferredValue = noSystemd != nil && noInstall != nil
	})
	return inferredValue
}

// TrustedOwner reports whether a path owned by uid may hold state this process trusts: root's always, and in user
// mode also the invoking user's own.
func TrustedOwner(uid uint32) bool { return uid == 0 || Enabled() && uid == uint32(euid()) }

// OwnerUID is the owner new trusted files get: root, or the invoking user in user mode.
func OwnerUID() int {
	if Enabled() {
		return euid()
	}
	return 0
}

// OwnerGID is OwnerUID's group.
func OwnerGID() int {
	if Enabled() {
		return os.Getegid()
	}
	return 0
}
