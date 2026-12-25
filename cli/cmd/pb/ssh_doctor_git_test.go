package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

type gitExit int

func (e gitExit) Error() string { return "git failed" }
func (e gitExit) ExitCode() int { return int(e) }

func TestGitIsPointedAtWindowsOpenSSH(t *testing.T) {
	const unset = gitExit(1)
	for name, c := range map[string]struct {
		goos, noFile, noGit string
		env                 string
		get, set            error
		sets                bool
		says                string
	}{
		"not set":                       {goos: "windows", get: unset, sets: true, says: "Git now uses"},
		"not set, writing fails":        {goos: "windows", get: unset, set: gitExit(255), sets: true, says: "Run once: " + gitForWindowsSSHFix},
		"an ssh program is set":         {goos: "windows"},
		"the configuration is broken":   {goos: "windows", get: gitExit(128)},
		"git did not answer":            {goos: "windows", get: errors.New("timeout")},
		"PuTTY chosen in the installer": {goos: "windows", get: unset, env: "GIT_SSH"},
		"a command in the environment":  {goos: "windows", get: unset, env: "GIT_SSH_COMMAND"},
		"no built-in OpenSSH":           {goos: "windows", get: unset, noFile: "yes"},
		"no Git":                        {goos: "windows", get: unset, noGit: "yes"},
		"Linux":                         {goos: "linux", get: unset},
		"macOS":                         {goos: "darwin", get: unset},
	} {
		t.Run(name, func(t *testing.T) {
			var written []string
			git := gitOnThisComputer{goos: c.goos,
				lookPath: func(string) (string, error) {
					if c.noGit != "" {
						return "", errors.New("not found")
					}
					return "git", nil
				},
				getenv: func(name string) string {
					if name == c.env {
						return "plink.exe"
					}
					return ""
				},
				exists: func(path string) bool { return path == windowsSSHProgram && c.noFile == "" },
				git: func(args ...string) (string, error) {
					if slices.Contains(args, "--get") {
						return "", c.get
					}
					written = args
					return "", c.set
				}}
			if got := git.advice() != ""; got != c.sets {
				t.Errorf("advises = %v, want %v", got, c.sets)
			}
			says := git.useWindowsSSH()
			if !strings.Contains(says, c.says) || (says == "") != (c.says == "") {
				t.Errorf("says %q, want %q", says, c.says)
			}
			var want []string
			if c.sets {
				want = []string{"config", "--global", "core.sshCommand", windowsSSHProgram}
			}
			if !slices.Equal(written, want) {
				t.Errorf("ran git %q, want %q", written, want)
			}
		})
	}
}
