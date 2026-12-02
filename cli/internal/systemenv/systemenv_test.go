package systemenv

import (
	"os"
	"path/filepath"
	"testing"
)

func testEnv(t *testing.T, goos string, dirs ...string) Env {
	root := t.TempDir()
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return Env{GOOS: goos, Root: root, Getenv: func(name string) string {
		switch name {
		case "WINDIR", "ProgramFiles", "ProgramData":
			return filepath.Join(root, name)
		}
		return ""
	}, Exists: func(path string) bool { _, err := os.Stat(path); return err == nil }}
}

func rel(t *testing.T, e Env, files []File) []string {
	var out []string
	for _, f := range files {
		r, err := filepath.Rel(e.Root, f.Path)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func TestFilesPerOS(t *testing.T) {
	for _, tc := range []struct {
		name, goos string
		dirs       []string
		want       []string
	}{
		{"bare linux", "linux", nil, []string{"etc/profile.d/paperboat-env.sh"}},
		{"debian", "linux", []string{"etc/bash.bashrc", "etc/zsh", "etc/fish"}, []string{"etc/profile.d/paperboat-env.sh", "etc/bash.bashrc", "etc/zsh/zshenv", "etc/fish/conf.d/paperboat-env.fish"}},
		{"fedora", "linux", []string{"etc/bashrc", "usr/bin/zsh"}, []string{"etc/profile.d/paperboat-env.sh", "etc/bashrc", "etc/zshenv"}},
		{"macos", "darwin", []string{"opt/homebrew/etc/fish"}, []string{"etc/bashrc", "etc/zshenv", "opt/homebrew/etc/fish/conf.d/paperboat-env.fish"}},
		{"windows", "windows", []string{"ProgramFiles/PowerShell/7"}, []string{"WINDIR/System32/WindowsPowerShell/v1.0/profile.ps1", "ProgramFiles/PowerShell/7/profile.ps1"}},
		{"windows without pwsh", "windows", nil, []string{"WINDIR/System32/WindowsPowerShell/v1.0/profile.ps1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := testEnv(t, tc.goos, tc.dirs...)
			got := rel(t, e, e.Files())
			if len(got) != len(tc.want) {
				t.Fatalf("files %v, want %v", got, tc.want)
			}
			for i := range got {
				if filepath.ToSlash(got[i]) != tc.want[i] {
					t.Fatalf("files %v, want %v", got, tc.want)
				}
			}
		})
	}
}
