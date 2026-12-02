//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func shellPathHome(t *testing.T, files ...string) (string, string) {
	t.Helper()
	home := t.TempDir()
	for _, name := range files {
		path := filepath.Join(home, name)
		if strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(path, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("# user line\nexport EDITOR=vi\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	return home, bin
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// 2026.12.01.1: "zsh: command not found: pb" after a curl install. The install adds ~/.local/bin to the user's
// shell startup files in one marked block; re-running changes nothing; uninstall removes exactly that block.
func TestInstallAddsPBToShellPathOnceAndUninstallRemovesIt(t *testing.T) {
	home, bin := shellPathHome(t, ".zshrc", ".zprofile", ".bash_profile", ".config/fish/")
	uid := os.Getuid()
	written, err := addInstallDirToShellPath(home, bin, "/usr/bin:/bin", uid, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(home, ".zshrc"), filepath.Join(home, ".zprofile"), filepath.Join(home, ".bash_profile"), filepath.Join(home, ".config", "fish", "conf.d", "paperboat.fish")}
	if runtime.GOOS == "linux" {
		want = []string{want[0], want[1], filepath.Join(home, ".bashrc"), want[2], want[3]}
	}
	if strings.Join(written, ",") != strings.Join(want, ",") {
		t.Fatalf("written %v, want %v", written, want)
	}
	zshrc := readFile(t, filepath.Join(home, ".zshrc"))
	if !strings.HasPrefix(zshrc, "# user line\nexport EDITOR=vi\n\n# >>> paperboat >>>\n") || !strings.Contains(zshrc, "export PATH='"+bin+"'\":${PATH}\"") || !strings.HasSuffix(zshrc, "# <<< paperboat <<<\n") {
		t.Fatalf(".zshrc = %q", zshrc)
	}
	if fish := readFile(t, want[len(want)-1]); !strings.Contains(fish, "fish_add_path -g '"+bin+"'") {
		t.Fatalf("fish = %q", fish)
	}
	if _, err := os.Stat(filepath.Join(home, ".profile")); err == nil {
		t.Fatal(".profile written although .bash_profile exists")
	}
	before := readFile(t, filepath.Join(home, ".zshrc"))
	if _, err := addInstallDirToShellPath(home, bin, "/usr/bin", uid, false); err != nil {
		t.Fatal(err)
	}
	if after := readFile(t, filepath.Join(home, ".zshrc")); after != before || strings.Count(after, "# >>> paperboat >>>") != 1 {
		t.Fatalf("re-run changed .zshrc: %q", after)
	}
	removed, err := removeShellPathBlocks(home, uid)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != len(want) {
		t.Fatalf("removed %v", removed)
	}
	if got := readFile(t, filepath.Join(home, ".zshrc")); got != "# user line\nexport EDITOR=vi\n" {
		t.Fatalf(".zshrc after uninstall = %q", got)
	}
	if _, err := os.Stat(want[len(want)-1]); err == nil {
		t.Fatal("fish file left after uninstall")
	}
}

func TestInstallCreatesStartupFilesWhenThereAreNone(t *testing.T) {
	home, bin := shellPathHome(t)
	if _, err := addInstallDirToShellPath(home, bin, "/usr/bin", os.Getuid(), false); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".zshrc", ".profile"} {
		if got := readFile(t, filepath.Join(home, name)); !strings.HasPrefix(got, "# >>> paperboat >>>\n") {
			t.Fatalf("%s = %q", name, got)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "fish")); err == nil {
		t.Fatal("fish config created although fish is not set up")
	}
}

func TestInstallLeavesStartupFilesWhenOnPathOptedOutOrRoot(t *testing.T) {
	home, bin := shellPathHome(t, ".zshrc")
	for name, call := range map[string]func() ([]string, error){
		"already on PATH": func() ([]string, error) {
			return addInstallDirToShellPath(home, bin, "/usr/bin:"+bin, os.Getuid(), false)
		},
		"opted out": func() ([]string, error) { return addInstallDirToShellPath(home, bin, "/usr/bin", os.Getuid(), true) },
		"root":      func() ([]string, error) { return addInstallDirToShellPath(home, bin, "/usr/bin", 0, false) },
	} {
		if written, err := call(); err != nil || len(written) != 0 {
			t.Fatalf("%s: wrote %v, %v", name, written, err)
		}
		if got := readFile(t, filepath.Join(home, ".zshrc")); strings.Contains(got, "paperboat") {
			t.Fatalf("%s: .zshrc changed: %q", name, got)
		}
	}
}

func TestInstallNeverWritesAStartupFileOwnedBySomeoneElse(t *testing.T) {
	home, bin := shellPathHome(t, ".zshrc")
	if _, err := writeShellPathBlock(filepath.Join(home, ".zshrc"), posixPathBlock(bin), os.Getuid()+1); err == nil {
		t.Fatal("wrote a file owned by another user")
	}
}

// A new login shell (with only the system PATH) finds pb by name after the install.
func TestNewLoginShellResolvesPB(t *testing.T) {
	for _, shell := range []string{"zsh", "bash"} {
		path, err := exec.LookPath(shell)
		if err != nil {
			continue
		}
		home, bin := shellPathHome(t)
		env := []string{"HOME=" + home, "PATH=/usr/bin:/bin", "TERM=dumb", "ZDOTDIR=" + home}
		if shell == "bash" && !loginShellReadsHome(t, path, home, env) {
			// Blacksmith's runner image makes bash -l read the runner's own ~/.bash_profile whatever HOME says.
			t.Logf("skipping bash: this host's login bash does not read %s/.profile", home)
			continue
		}
		if err := os.WriteFile(filepath.Join(bin, "pb"), []byte("#!/bin/sh\necho pb-ok\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := addInstallDirToShellPath(home, bin, "/usr/bin:/bin", os.Getuid(), false); err != nil {
			t.Fatal(err)
		}
		args := []string{"-l", "-c", "pb"}
		if shell == "zsh" {
			args = []string{"-l", "-i", "-c", "pb"}
		}
		command := exec.Command(path, args...)
		command.Env = env
		output, err := command.CombinedOutput()
		if err != nil || !strings.Contains(string(output), "pb-ok") {
			t.Fatalf("%s login shell: %v %q", shell, err, output)
		}
	}
}

// bash -l reads ~/.bash_profile, else ~/.bash_login, else ~/.profile: the block goes into the one it reads.
func TestShellPathPlanUsesTheLoginFileBashReads(t *testing.T) {
	for _, tc := range []struct {
		files []string
		want  string
	}{
		{nil, ".profile"},
		{[]string{".profile", ".bash_login"}, ".bash_login"},
		{[]string{".bash_login", ".bash_profile"}, ".bash_profile"},
	} {
		home, _ := shellPathHome(t, tc.files...)
		posix, _ := shellPathPlan(home, "darwin")
		if got := posix[len(posix)-1]; got != filepath.Join(home, tc.want) {
			t.Fatalf("files %v: login file %s, want %s", tc.files, got, tc.want)
		}
	}
}

// loginShellReadsHome reports whether bash -l with env reads home's ~/.profile (it must, for the test to mean anything).
func loginShellReadsHome(t *testing.T, bash, home string, env []string) bool {
	t.Helper()
	profile := filepath.Join(home, ".profile")
	if err := os.WriteFile(profile, []byte("echo profile-read\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(profile)
	command := exec.Command(bash, "-l", "-c", "true")
	command.Env = env
	output, _ := command.CombinedOutput()
	return strings.Contains(string(output), "profile-read")
}
