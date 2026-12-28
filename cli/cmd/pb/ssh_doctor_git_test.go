package main

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type gitExit int

func (e gitExit) Error() string { return "git failed" }
func (e gitExit) ExitCode() int { return int(e) }

func TestGitAsksPbForSSHOnWindows(t *testing.T) {
	const unset = gitExit(1)
	for name, c := range map[string]struct {
		goos, env string
		noGit     bool
		rules     bool // the configuration has an includeIf
		get, set  error
		sets      bool
		says      string
	}{
		"not set":                       {goos: "windows", get: unset, sets: true, says: "Git can now clone"},
		"not set, writing fails":        {goos: "windows", get: unset, set: gitExit(255), sets: true, says: "run pb install again"},
		"an ssh program is set":         {goos: "windows"},
		"the configuration is broken":   {goos: "windows", get: gitExit(128)},
		"git did not answer":            {goos: "windows", get: errors.New("timeout")},
		"PuTTY chosen in the installer": {goos: "windows", get: unset, env: "GIT_SSH"},
		"a command in the environment":  {goos: "windows", get: unset, env: "GIT_SSH_COMMAND"},
		"rules for some folders":        {goos: "windows", get: unset, rules: true},
		"no Git":                        {goos: "windows", get: unset, noGit: true},
		"Linux":                         {goos: "linux", get: unset},
		"macOS":                         {goos: "darwin", get: unset},
	} {
		t.Run(name, func(t *testing.T) {
			var written []string
			git := gitOnThisComputer{goos: c.goos,
				lookPath: func(string) (string, error) {
					if c.noGit {
						return "", errors.New("not found")
					}
					return `C:\Program Files\Git\cmd\git.exe`, nil
				},
				getenv: func(name string) string {
					if name == c.env {
						return "plink.exe"
					}
					return ""
				},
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
			if got := git.usesItsOwnSSH(); got != c.sets {
				t.Errorf("uses its own = %v, want %v", got, c.sets)
			}
			says := git.usePb(`C:\Users\O'Hara\pb.exe`)
			if !strings.Contains(says, c.says) || (says == "") != (c.says == "") {
				t.Errorf("says %q, want %q", says, c.says)
			}
			var want []string
			if c.sets {
				want = []string{"config", "--global", "core.sshCommand", `'C:/Users/O'\''Hara/pb.exe' __git-ssh`}
			}
			if !slices.Equal(written, want) {
				t.Errorf("ran git %q, want %q", written, want)
			}
		})
	}
}

// Git without its ssh program reaches no address at all, so an uninstall takes pb out again, and only pb.
func TestUninstallTakesPbOutOfGit(t *testing.T) {
	for value, want := range map[string]bool{"'C:/Program Files/Paperboat/pb.exe' __git-ssh": true, "C:/Windows/System32/OpenSSH/ssh.exe": false, "": false} {
		unset := false
		git := gitOnThisComputer{goos: "windows", git: func(args ...string) (string, error) {
			if slices.Contains(args, "--unset") {
				unset = true
			} else if value == "" {
				return "", gitExit(1)
			}
			return value, nil
		}}
		if err := git.leavePb(); err != nil || unset != want {
			t.Errorf("%q: unset = %v, %v; want %v", value, unset, err, want)
		}
	}
}

func TestGitSSHArguments(t *testing.T) {
	for line, want := range map[string]gitSSHCall{
		"me@box.example.test git-upload-pack '/r'":                           {host: "me@box.example.test", command: []string{"git-upload-pack", "'/r'"}},
		"-o SendEnv=GIT_PROTOCOL box.example.test git-receive-pack r":        {host: "box.example.test", command: []string{"git-receive-pack", "r"}},
		"-4 -oSendEnv=GIT_PROTOCOL -- box.example.test git-lfs-authenticate": {host: "box.example.test", command: []string{"git-lfs-authenticate"}},
		"-p 2222 git@box.example.test git-upload-pack r":                     {host: "git@box.example.test", command: []string{"git-upload-pack", "r"}, port: true},
		"-G box.example.test": {host: "box.example.test", command: []string{}, probe: true},
		"-o":                  {},
	} {
		if got := parseGitSSH(strings.Fields(line)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, want %+v", line, got, want)
		}
	}
}
