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
	"strconv"
)

// Env is set to "1" by pb daemon --foreground in user mode for itself and every child it starts.
const Env = "PAPERBOAT_USER_MODE"

// euid is a variable so tests choose the caller.
var euid = os.Geteuid

// Enabled reports a non-root process running in user mode.
func Enabled() bool { return euid() != 0 && os.Getenv(Env) == "1" }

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

// String is for diagnostics.
func String() string {
	if Enabled() {
		return "user mode (uid " + strconv.Itoa(euid()) + ")"
	}
	return "system mode"
}
