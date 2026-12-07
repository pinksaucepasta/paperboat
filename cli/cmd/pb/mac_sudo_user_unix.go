//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"syscall"
)

// macRootRunsAsSudoUser makes `pb install`, `pb pair`, `pb update` and `pb reset` run with sudo on macOS act for the
// user who ran sudo: pb runs itself again as that user (their uid, groups and HOME; SUDO_* dropped) and exits with its
// status. Only a root run with no normal user to act for is refused.
func macRootRunsAsSudoUser(platform string, euid int) error {
	if refuseMacRootInstall(platform, euid) == nil {
		return nil
	}
	// sudo sets SUDO_UID/SUDO_GID; a CGO-less build cannot look macOS users up (they are not in /etc/passwd).
	name := os.Getenv("SUDO_USER")
	uid, uidErr := strconv.ParseUint(os.Getenv("SUDO_UID"), 10, 32)
	gid, gidErr := strconv.ParseUint(os.Getenv("SUDO_GID"), 10, 32)
	executable, exeErr := os.Executable()
	if name == "" || name == "root" || uidErr != nil || gidErr != nil || uid == 0 || exeErr != nil {
		return commandRejection{reason: commandRejectMacRootInstall}
	}
	home := "/Users/" + name
	if account, err := user.Lookup(name); err == nil && account.HomeDir != "" {
		home = account.HomeDir
	}
	var groups []uint32
	if output, err := exec.Command("/usr/bin/id", "-G", name).Output(); err == nil { // other-os: macOS only
		for _, id := range strings.Fields(string(output)) {
			if value, err := strconv.ParseUint(id, 10, 32); err == nil {
				groups = append(groups, uint32(value))
			}
		}
	}
	environment := []string{"HOME=" + home, "USER=" + name, "LOGNAME=" + name}
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name == "HOME" || name == "USER" || name == "LOGNAME" || strings.HasPrefix(name, "SUDO_") {
			continue
		}
		environment = append(environment, entry)
	}
	// macOS setgroups takes at most 16 groups (NGROUPS); an admin user often has more, which failed the start.
	if len(groups) > 16 {
		groups = groups[:16]
	}
	child := exec.Command(executable, os.Args[1:]...) // other-os: macOS only
	child.Stdin, child.Stdout, child.Stderr, child.Env = os.Stdin, os.Stdout, os.Stderr, environment
	child.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: groups}}
	err := child.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.ExitCode())
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "pb could not start as %s: %v\n", name, err)
		return commandRejection{reason: commandRejectMacRootInstall}
	}
	os.Exit(0)
	return nil
}
