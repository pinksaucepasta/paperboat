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

// Windows' built-in OpenSSH reaches the Paperboat managed agent; Git for Windows' own MSYS ssh cannot (its agent is a
// Windows named pipe). So Git (clone, push, fetch over ssh) has to use the built-in one.
const (
	windowsSSHProgram   = "C:/Windows/System32/OpenSSH/ssh.exe"
	gitForWindowsSSHFix = "git config --global core.sshCommand " + windowsSSHProgram
)

// gitOnThisComputer is what decides whether Git is pointed at the built-in OpenSSH.
type gitOnThisComputer struct {
	goos     string
	lookPath func(string) (string, error)
	getenv   func(string) string
	exists   func(string) bool
	git      func(args ...string) (string, error)
}

func thisComputersGit(ctx context.Context) gitOnThisComputer {
	return gitOnThisComputer{goos: runtime.GOOS, lookPath: exec.LookPath, getenv: os.Getenv,
		exists: func(path string) bool { _, err := os.Stat(path); return err == nil },
		git: func(args ...string) (string, error) {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			// user-console: the git child of the user's own `pb install` or `pb ssh doctor`.
			out, err := exec.CommandContext(ctx, "git", args...).Output()
			return strings.TrimSpace(string(out)), err
		}}
}

// usesItsOwnSSH reports whether this is Windows with Git and OpenSSH, and nobody chose an ssh program for Git: not in
// any Git configuration, and not in the environment (the Git installer sets GIT_SSH for PuTTY's plink). It is also left
// alone where the built-in OpenSSH would find other keys than Git's own: a home folder that is not the Windows one, a
// running agent of Git Bash (its socket is no named pipe), a 32-bit Git (Windows gives it another System32).
func (g gitOnThisComputer) usesItsOwnSSH() bool {
	if g.goos != "windows" || g.getenv("GIT_SSH") != "" || g.getenv("GIT_SSH_COMMAND") != "" || !g.exists(windowsSSHProgram) {
		return false
	}
	if home := g.getenv("HOME"); home != "" && !strings.EqualFold(windowsPath(home), windowsPath(g.getenv("USERPROFILE"))) {
		return false
	}
	if agent := g.getenv("SSH_AUTH_SOCK"); agent != "" && !strings.HasPrefix(windowsPath(agent), `\\.\pipe\`) {
		return false
	}
	program, err := g.lookPath("git")
	if err != nil || strings.Contains(strings.ToLower(program), "(x86)") {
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

// windowsPath writes a path with backslashes and no last one; Git Bash's /c/Users/me is C:\Users\me.
func windowsPath(path string) string {
	if len(path) >= 3 && path[0] == '/' && path[2] == '/' {
		path = path[1:2] + ":" + path[2:]
	}
	return strings.TrimRight(strings.ReplaceAll(path, "/", `\`), `\`)
}

// advice is the command that points Git at the built-in OpenSSH, or "" when there is nothing to do.
func (g gitOnThisComputer) advice() string {
	if !g.usesItsOwnSSH() {
		return ""
	}
	return gitForWindowsSSHFix
}

// pointGitAtWindowsSSH is what `pb install` does; a command test never changes this computer's Git.
func pointGitAtWindowsSSH(ctx context.Context) string {
	if testing.Testing() {
		return ""
	}
	return thisComputersGit(ctx).useWindowsSSH()
}

// useWindowsSSH points Git at the built-in OpenSSH, and returns what to tell the user ("" when nothing was to do).
func (g gitOnThisComputer) useWindowsSSH() string {
	if !g.usesItsOwnSSH() {
		return ""
	}
	if _, err := g.git("config", "--global", "core.sshCommand", windowsSSHProgram); err != nil {
		return "Git still uses its own ssh, which cannot reach your machines through Paperboat. Run once: " + gitForWindowsSSHFix
	}
	return "Git now uses Windows' own OpenSSH for every ssh address, so it can reach your machines. To undo: git config --global --unset core.sshCommand"
}
