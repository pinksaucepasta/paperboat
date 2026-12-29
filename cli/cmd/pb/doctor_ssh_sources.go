package main

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"runtime"
	"strconv"
	"time"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
)

// doctorSSHSourcesCheck reports a Mac whose machine guard cannot give managed SSH its source addresses. The host bridge
// reaches sshd from one loopback address per user (wire.LoopbackSource), so one user's failed logins (OpenSSH 9.8+
// PerSourcePenalties) never block the others; macOS routes only the addresses its machine guard adds, while a user is
// connected. guardErr: no guard answers, and the bridge connects from the shared 127.0.0.1. addErr: it could not add one.
func doctorSSHSourcesCheck(guardErr, addErr error) doctorpkg.Check {
	check := doctorpkg.Check{Category: "local", Code: "managed_ssh_sources", Status: doctorpkg.StatusPass, Summary: "Managed SSH reaches this computer's sshd from a separate loopback address for each user."}
	switch {
	case guardErr != nil:
		check.Summary = "The machine guard, which adds a separate loopback address for each managed SSH user, does not answer, so managed SSH from every user shares 127.0.0.1: one user's failed SSH logins can make sshd refuse everyone's managed SSH to this computer for up to 10 minutes."
	case addErr != nil:
		check.Summary = fmt.Sprintf("The machine guard could not add a managed SSH source address, so managed SSH to this computer fails: %v.", addErr)
	default:
		return check
	}
	check.Status = doctorpkg.StatusWarning
	check.Recovery, check.Fix = "Run `pb daemon restart`; the machine guard inside the Paperboat service adds the addresses.", "pb daemon restart"
	return check
}

// doctorSSHPortCheck reports a port set with `pb config set ssh-target-port` that no SSH server answers on. Every pb ssh
// to this computer needs one; an unset or default port is the readiness check's business.
func doctorSSHPortCheck(ctx context.Context) doctorpkg.Check {
	check := doctorpkg.Check{Category: "local", Code: "managed_ssh_port", Status: doctorpkg.StatusPass, Summary: "The configured SSH port is in use."}
	port, set := configuredSSHTargetPort()
	if !set || port == 22 || runtime.GOOS == "windows" { // Windows serves its installed sshd generation's port, not this one
		check.Summary = "Managed SSH uses the default port."
		return check
	}
	if _, err := managedssh.ProbeLoopbackSSH(ctx, port, 3*time.Second); err != nil {
		check.Status = doctorpkg.StatusWarning
		check.Summary = fmt.Sprintf("No SSH server answers on port %d of this computer, the port Paperboat is set to use for pb ssh.", port)
		if usermode.Enabled() { // Paperboat runs its own sshd there, when the image has one
			check.Summary = "pb ssh cannot reach this container: it has no SSH server, and only root can install one."
			if _, err := user.LookupId(strconv.Itoa(os.Geteuid())); err != nil {
				check.Summary = fmt.Sprintf("pb ssh cannot reach this container: OpenSSH serves only user ids with an account, and %d has none in /etc/passwd.", os.Geteuid())
				check.Recovery = "Add the account to the image (as root: useradd -u <id> ...), then restart the container. `pb connect` and `pb exec` work without it."
				return check
			}
			check.Recovery = "Add openssh-server to the image (as root: apt-get install openssh-server), then restart the container. `pb connect` and `pb exec` work without it."
			return check
		}
		check.Recovery = "Start the SSH server on that port, or set the right one with `pb config set ssh-target-port <port>`."
		check.Fix = "pb config set ssh-target-port <port>"
	}
	return check
}
