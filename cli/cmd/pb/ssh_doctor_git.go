package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Git for Windows' own ssh cannot use the Paperboat agent (a Windows named pipe), and Windows' built-in OpenSSH hangs when
// Git runs without a console, as in an agent's or an SSH session (Win32-OpenSSH #389, #1748). So Git asks pb for every ssh
// address: pb speaks SSH itself to a Paperboat machine and starts Git's own ssh for any other (git_ssh.go).
const gitSSHCommand = "__git-ssh"

// gitOnThisComputer is what decides whether Git is pointed at pb.
type gitOnThisComputer struct {
	goos     string
	lookPath func(string) (string, error)
	getenv   func(string) string
	git      func(args ...string) (string, error)
}

func thisComputersGit(ctx context.Context) gitOnThisComputer {
	return gitOnThisComputer{goos: runtime.GOOS, lookPath: exec.LookPath, getenv: os.Getenv,
		git: func(args ...string) (string, error) {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			// user-console: the git child of the user's own `pb install` or `pb ssh doctor`.
			out, err := exec.CommandContext(ctx, "git", args...).Output()
			return strings.TrimSpace(string(out)), err
		}}
}

// usesItsOwnSSH reports whether this is Windows with Git, and nobody chose an ssh program for Git: not in any Git
// configuration, and not in the environment (the Git installer sets GIT_SSH for PuTTY's plink).
func (g gitOnThisComputer) usesItsOwnSSH() bool {
	if g.goos != "windows" || g.getenv("GIT_SSH") != "" || g.getenv("GIT_SSH_COMMAND") != "" {
		return false
	}
	if _, err := g.lookPath("git"); err != nil {
		return false
	}
	// A rule for some folders (includeIf) may choose an ssh program, and what is written after it would win.
	return g.notSet("--get", "core.sshCommand") && g.notSet("--get-regexp", `^includeif\.`)
}

// notSet is false also for a configuration that cannot be read.
func (g gitOnThisComputer) notSet(query ...string) bool {
	_, err := g.git(append([]string{"config"}, query...)...)
	var exit interface{ ExitCode() int }
	return errors.As(err, &exit) && exit.ExitCode() == 1 // 1: nothing found
}

// pointGitAtPb is what `pb install` does; a command test never changes this computer's Git.
func pointGitAtPb(ctx context.Context, executable string) string {
	if testing.Testing() {
		return ""
	}
	return thisComputersGit(ctx).usePb(executable)
}

// usePb has Git ask pb for ssh addresses, and returns what to tell the user ("" when nothing was to do).
func (g gitOnThisComputer) usePb(executable string) string {
	if !g.usesItsOwnSSH() {
		return ""
	}
	// Git hands the value to its sh, which wants forward slashes and one quoted word.
	program := "'" + strings.ReplaceAll(strings.ReplaceAll(executable, `\`, "/"), "'", `'\''`) + "'"
	if _, err := g.git("config", "--global", "core.sshCommand", program+" "+gitSSHCommand); err != nil {
		return "Git could not be set up for your machines' addresses. Check that `git config --global --list` works, then run pb install again."
	}
	return "Git can now clone, pull and push over ssh with your machines."
}

// takePbOutOfGit is what `pb uninstall` does; like pointGitAtPb, never in a command test.
func takePbOutOfGit(ctx context.Context) error {
	if testing.Testing() {
		return nil
	}
	return thisComputersGit(ctx).leavePb()
}

// leavePb takes pb out of Git's configuration again: Git without its ssh program reaches no address.
func (g gitOnThisComputer) leavePb() error {
	if g.goos != "windows" {
		return nil
	}
	if value, err := g.git("config", "--global", "--get", "core.sshCommand"); err != nil || !strings.HasSuffix(value, " "+gitSSHCommand) {
		return nil // not set, not ours, or no Git
	}
	if _, err := g.git("config", "--global", "--unset", "core.sshCommand"); err != nil {
		return errors.New("Git still asks the removed pb for ssh addresses. Run: git config --global --unset core.sshCommand")
	}
	return nil
}
