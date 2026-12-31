package main

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// underSSH reports a session over SSH from the environment, as Tailscale's isSSHOverTailscale does (cli/ssh_unix.go), or,
// under sudo, which drops those variables, from the processes above this one. A variable for tests.
var underSSH = func(ctx context.Context) bool {
	if os.Getenv("SSH_CLIENT") != "" || os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return true
	}
	return os.Getenv("SUDO_UID") != "" && sshdAbove(ctx, os.Getpid())
}

// sshdAbove reports whether OpenSSH's server (sshd, sshd-session) is an ancestor of pid. Unknown is false: the prompt is
// then tried.
func sshdAbove(ctx context.Context, pid int) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for range 64 { // far deeper than any real session
		// other-os: only a Mac's certificate prompt asks (macPromptBlocked).
		output, err := exec.CommandContext(ctx, "/bin/ps", "-o", "ppid=,ucomm=", "-p", strconv.Itoa(pid)).Output()
		parent, name, ok := strings.Cut(strings.TrimSpace(string(output)), " ")
		if err != nil || !ok {
			return false
		}
		if strings.HasPrefix(strings.TrimSpace(name), "sshd") {
			return true
		}
		if pid, err = strconv.Atoi(parent); err != nil || pid <= 1 {
			return false
		}
	}
	return false
}
