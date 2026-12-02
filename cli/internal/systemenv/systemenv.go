// Package systemenv names the files of the machine-wide ENV hook a recipe machine gets (every
// shell of every user loads the recipe's vault ENV) and the local socket the daemon serves those
// values on. Non-root users never read the recipe key: they ask the daemon.
package systemenv

import (
	"os"
	"path/filepath"
)

// RecordSchema marks the machine-level record: it holds no values and no credentials, only which
// files the hook was written to, and is readable by every user.
const RecordSchema = "paperboat.env-hook-system/v1"

// ValuesPath is the daemon's one route on the socket.
const ValuesPath = "/v1/recipe-env"

// MaxResponse bounds the values answer a hook reads.
const MaxResponse = 1 << 20

// Record is the machine-level equivalent of the per-user env-hook.json.
type Record struct {
	Schema string   `json:"schema"`
	Files  []string `json:"files"`
}

// File is one startup file the hook writes. Owned files are ours alone and removed whole; the
// others are shared system files that get one marked line.
type File struct {
	Path  string
	Shell string // bash (POSIX sh syntax), zsh, fish or powershell
	Owned bool
	First bool // the line goes first (bash rc files that return early for non-interactive shells)
}

// Env is the environment the paths come from. Root prefixes every Unix path (tests use a temp dir;
// "" is the real root). Getenv and Exists stand in for the OS in tests.
type Env struct {
	GOOS   string
	Root   string
	Getenv func(string) string
	Exists func(string) bool
}

// Host is the real environment of this process.
func Host(goos string) Env {
	return Env{GOOS: goos, Getenv: os.Getenv, Exists: func(path string) bool { _, err := os.Stat(path); return err == nil }}
}

func (e Env) unix(parts ...string) string {
	return filepath.Join(append([]string{string(filepath.Separator) + e.Root}, parts...)...)
}

func (e Env) programData() string {
	if dir := e.Getenv("ProgramData"); dir != "" {
		return dir
	}
	return `C:\ProgramData`
}

// RecordPath is the machine-level record.
func (e Env) RecordPath() string {
	if e.GOOS == "windows" {
		return filepath.Join(e.programData(), "Paperboat", "env-hook.json")
	}
	return e.unix("etc", "paperboat", "env-hook.json")
}

// SocketPath is the daemon's values socket (AF_UNIX on every OS; Windows 10 1803+ has it).
func (e Env) SocketPath() string {
	if e.GOOS == "windows" {
		return filepath.Join(e.programData(), "Paperboat", "env.sock")
	}
	return e.unix("var", "run", "paperboat-env.sock")
}

// Files are the startup files every supported shell on this OS reads for every user. A shell that
// is not installed gets no file, except the always-present bash/sh files.
func (e Env) Files() []File {
	if e.GOOS == "windows" {
		var files []File
		if windir := firstNonEmpty(e.Getenv("WINDIR"), e.Getenv("SystemRoot"), `C:\Windows`); windir != "" {
			// AllUsersAllHosts of Windows PowerShell 5.1 ($PSHOME\profile.ps1).
			files = append(files, File{Path: filepath.Join(windir, "System32", "WindowsPowerShell", "v1.0", "profile.ps1"), Shell: "powershell"})
		}
		pwsh := filepath.Join(firstNonEmpty(e.Getenv("ProgramFiles"), `C:\Program Files`), "PowerShell", "7")
		if e.Exists(pwsh) {
			files = append(files, File{Path: filepath.Join(pwsh, "profile.ps1"), Shell: "powershell"})
		}
		return files
	}
	var files []File
	if e.GOOS == "darwin" {
		// macOS has no /etc/profile.d: /etc/profile sources /etc/bashrc, as does every interactive bash.
		files = append(files, File{Path: e.unix("etc", "bashrc"), Shell: "bash", First: true})
		files = append(files, File{Path: e.unix("etc", "zshenv"), Shell: "zsh"})
		for _, prefix := range [][]string{{"opt", "homebrew", "etc", "fish"}, {"usr", "local", "etc", "fish"}, {"etc", "fish"}} {
			if dir := e.unix(prefix...); e.Exists(dir) {
				files = append(files, File{Path: filepath.Join(dir, "conf.d", "paperboat-env.fish"), Shell: "fish", Owned: true})
			}
		}
		return files
	}
	// Login shells (bash, sh, dash) read /etc/profile.d; non-login bash (ssh commands, terminals) reads
	// the distribution's system bashrc, which returns early for non-interactive shells, so it goes first.
	files = append(files, File{Path: e.unix("etc", "profile.d", "paperboat-env.sh"), Shell: "bash", Owned: true})
	for _, rc := range []string{"bash.bashrc", "bashrc"} { // Debian/Ubuntu/Arch, Fedora/RHEL
		if path := e.unix("etc", rc); e.Exists(path) {
			files = append(files, File{Path: path, Shell: "bash", First: true})
		}
	}
	switch {
	case e.Exists(e.unix("etc", "zsh")): // Debian/Ubuntu
		files = append(files, File{Path: e.unix("etc", "zsh", "zshenv"), Shell: "zsh"})
	case e.Exists(e.unix("etc", "zshenv")) || e.Exists(e.unix("usr", "bin", "zsh")) || e.Exists(e.unix("bin", "zsh")):
		files = append(files, File{Path: e.unix("etc", "zshenv"), Shell: "zsh"})
	}
	if dir := e.unix("etc", "fish"); e.Exists(dir) {
		files = append(files, File{Path: filepath.Join(dir, "conf.d", "paperboat-env.fish"), Shell: "fish", Owned: true})
	}
	return files
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
