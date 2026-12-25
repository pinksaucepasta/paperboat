package main

import (
	"cmp"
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
		value               string // of env; plink.exe when empty
		git                 string // the program found
		rules               bool   // the configuration has an includeIf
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
		"rules for some folders":        {goos: "windows", get: unset, rules: true},
		"another home folder":           {goos: "windows", get: unset, env: "HOME", value: `D:\home`},
		"Git Bash's home folder":        {goos: "windows", get: unset, env: "HOME", value: "/c/Users/Me", sets: true, says: "Git now uses"},
		"Git Bash's agent":              {goos: "windows", get: unset, env: "SSH_AUTH_SOCK", value: "/tmp/ssh-x/agent.1"},
		"Windows' own agent":            {goos: "windows", get: unset, env: "SSH_AUTH_SOCK", value: `\\.\pipe\openssh-ssh-agent`, sets: true, says: "Git now uses"},
		"a 32-bit Git":                  {goos: "windows", get: unset, git: `C:\Program Files (x86)\Git\cmd\git.exe`},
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
					return cmp.Or(c.git, `C:\Program Files\Git\cmd\git.exe`), nil
				},
				getenv: func(name string) string {
					switch name {
					case c.env:
						return cmp.Or(c.value, "plink.exe")
					case "USERPROFILE":
						return `C:\Users\me`
					}
					return ""
				},
				exists: func(path string) bool { return path == windowsSSHProgram && c.noFile == "" },
				git: func(args ...string) (string, error) {
					switch {
					case slices.Contains(args, "--get"):
						return "", c.get
					case slices.Contains(args, "--get-regexp") && c.rules:
						return "includeif.gitdir:C:/work/.path C:/work/.gitconfig", nil
					case slices.Contains(args, "--get-regexp"):
						return "", unset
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
