// Package systemenv puts a recipe machine's vault ENV into the environment of everything on the
// machine: shells (profile.d, system bashrc, zshenv, fish conf.d), PAM sessions (/etc/environment:
// ssh, login, cron), the service manager (systemd DefaultEnvironment, launchd setenv, Windows machine
// environment), and pb's own exec/ssh launches
// (Values). A recipe sandbox has one pb install; the recipe author asked for these values everywhere.
package systemenv

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/envname"
)

// RecordSchema marks the machine record: the files written and the values, readable by every local
// user (the same values are in /etc/environment and profile.d for every shell anyway).
const RecordSchema = "paperboat.env-hook-system/v2"

// Marker ends each line the hook adds to a shared shell startup file.
const Marker = "# paperboat-env-hook"

// Block markers around the lines in /etc/environment (pam_env allows no trailing comments).
const (
	BlockBegin = "# >>> paperboat recipe ENV (pb uninstall removes this block) >>>"
	BlockEnd   = "# <<< paperboat recipe ENV <<<"
)

// Record is the machine-level record.
type Record struct {
	Schema string            `json:"schema"`
	Files  []string          `json:"files"`
	Values map[string]string `json:"values"`
	// PendingUnset are names (never values) a refused or slow service manager still holds; the next
	// change unsets them again.
	PendingUnset []string `json:"pendingUnset,omitempty"`
}

// Env is the environment the paths come from. Root prefixes every Unix path (tests use a temp dir;
// "" is the real root). Getenv and Exists stand in for the OS in tests.
type Env struct {
	GOOS   string
	Root   string
	Getenv func(string) string
	Exists func(string) bool
	// Home is set when pb runs as a plain user: the ENV goes to that user's startup files and config
	// dir (rustup's ~/.profile, ~/.bashrc, ~/.zshenv; fish conf.d) instead of /etc.
	Home string
	// UserHome is set when a plain user's pb reads the ENV root installed machine-wide: it never
	// writes /etc, and its own earlier copy there is removed so it cannot shadow root's values.
	UserHome string
}

// Host is the real environment of this process.
func Host(goos string) Env {
	e := Env{GOOS: goos, Getenv: os.Getenv, Exists: func(path string) bool { _, err := os.Stat(path); return err == nil }}
	if !admin() {
		home, _ := os.UserHomeDir()
		return e.forUser(home)
	}
	return e
}

// forUser is a plain user's scope: the system one when root installed the ENV there (the user reads
// it), else the user's own home.
func (e Env) forUser(home string) Env {
	if e.Exists(e.RecordPath()) {
		e.UserHome = home
	} else {
		e.Home = home
	}
	return e
}

func (e Env) unix(parts ...string) string {
	base := e.Root
	if base == "" {
		base = string(filepath.Separator)
	}
	return filepath.Join(append([]string{base}, parts...)...)
}

func (e Env) dataDir() string {
	if e.Home != "" {
		if e.GOOS == "windows" {
			return filepath.Join(e.Home, "AppData", "Local", "Paperboat")
		}
		return filepath.Join(e.Home, ".config", "paperboat")
	}
	if e.GOOS == "windows" {
		dir := e.Getenv("ProgramData")
		if dir == "" {
			dir = `C:\ProgramData`
		}
		return filepath.Join(dir, "Paperboat")
	}
	return e.unix("etc", "paperboat")
}

// RecordPath is the machine record (0644).
func (e Env) RecordPath() string {
	if e.Home != "" { // the user's config dir also holds `pb env hook`'s own env-hook.json
		return filepath.Join(e.dataDir(), "recipe-env.json")
	}
	return filepath.Join(e.dataDir(), "env-hook.json")
}

// Kind says how a file is written.
type Kind int

const (
	KindShellExports     Kind = iota // owned: export NAME='value' lines
	KindFishExports                  // owned: set -gx NAME 'value' lines
	KindSourceLine                   // shared: one marked line that sources the exports file
	KindEnvironmentBlock             // shared: /etc/environment block
	KindSystemd                      // owned: systemd manager drop-in
)

// File is one file the hook writes.
type File struct {
	Path  string
	Kind  Kind
	First bool   // source line goes first (bashrc files that return early for non-interactive shells)
	Shell string // for a source line: the shell reading it
}

// Owned reports whether the file is the hook's alone (removed whole on uninstall).
func (f File) Owned() bool {
	return f.Kind != KindSourceLine && f.Kind != KindEnvironmentBlock
}

// Systemd reports whether systemd is the running service manager (no systemd in most containers).
func (e Env) Systemd() bool { return e.GOOS == "linux" && e.Exists(e.unix("run", "systemd", "system")) }

// ExportsPath is the sh exports file the shared startup files source.
func (e Env) ExportsPath() string {
	if e.Home != "" {
		return filepath.Join(e.dataDir(), "env.sh")
	}
	if e.GOOS == "darwin" {
		return e.unix("etc", "paperboat", "env.sh") // macOS has no /etc/profile.d
	}
	return e.unix("etc", "profile.d", "paperboat-env.sh")
}

// Files are the files every supported consumer on this OS reads. A shell that is not installed gets
// no file.
func (e Env) Files() []File {
	files := []File{}
	if e.GOOS == "windows" {
		// The machine environment (registry) reaches every new process; PowerShell needs no profile.
		return files
	}
	files = append(files, File{Path: e.ExportsPath(), Kind: KindShellExports})
	if e.Home != "" {
		return append(files, e.userFiles()...)
	}
	if e.GOOS == "darwin" {
		files = append(files, File{Path: e.unix("etc", "bashrc"), Kind: KindSourceLine, Shell: "bash", First: true})
		files = append(files, File{Path: e.unix("etc", "zshenv"), Kind: KindSourceLine, Shell: "zsh"})
		for _, prefix := range [][]string{{"opt", "homebrew", "etc", "fish"}, {"usr", "local", "etc", "fish"}, {"etc", "fish"}} {
			if dir := e.unix(prefix...); e.Exists(dir) {
				files = append(files, File{Path: filepath.Join(dir, "conf.d", "paperboat-env.fish"), Kind: KindFishExports})
			}
		}
		return files
	}
	// Non-login bash (ssh commands, `docker exec -it c bash`) reads the distribution's system bashrc,
	// which returns early for non-interactive shells, so the line goes first. In a container without
	// one, bash.bashrc is created: Debian-family bash reads it.
	bashrc := false
	for _, rc := range []string{"bash.bashrc", "bashrc"} { // Debian/Ubuntu/Arch, Fedora/RHEL
		if path := e.unix("etc", rc); e.Exists(path) {
			files = append(files, File{Path: path, Kind: KindSourceLine, Shell: "bash", First: true})
			bashrc = true
		}
	}
	if !bashrc {
		files = append(files, File{Path: e.unix("etc", "bash.bashrc"), Kind: KindSourceLine, Shell: "bash", First: true})
	}
	switch {
	case e.Exists(e.unix("etc", "zsh")):
		files = append(files, File{Path: e.unix("etc", "zsh", "zshenv"), Kind: KindSourceLine, Shell: "zsh"})
	case e.Exists(e.unix("etc", "zshenv")) || e.Exists(e.unix("usr", "bin", "zsh")) || e.Exists(e.unix("bin", "zsh")):
		files = append(files, File{Path: e.unix("etc", "zshenv"), Kind: KindSourceLine, Shell: "zsh"})
	}
	if dir := e.unix("etc", "fish"); e.Exists(dir) {
		files = append(files, File{Path: filepath.Join(dir, "conf.d", "paperboat-env.fish"), Kind: KindFishExports})
	}
	// pam_env reads /etc/environment for ssh (also `ssh host cmd`), login and cron sessions.
	files = append(files, File{Path: e.unix("etc", "environment"), Kind: KindEnvironmentBlock})
	if e.Systemd() {
		files = append(files, File{Path: e.unix("etc", "systemd", "system.conf.d", "paperboat-env.conf"), Kind: KindSystemd})
	}
	return files
}

// userFiles are a plain user's startup files, the ones rustup writes (src/cli/self_update/shell.rs):
// ~/.profile for login shells, ~/.bashrc first (it returns early when not interactive), ~/.bash_profile
// when it exists (bash then skips ~/.profile), ~/.zshenv, and fish conf.d when fish is set up.
func (e Env) userFiles() []File {
	home := func(parts ...string) string { return filepath.Join(append([]string{e.Home}, parts...)...) }
	files := []File{
		{Path: home(".profile"), Kind: KindSourceLine, Shell: "sh"},
		{Path: home(".bashrc"), Kind: KindSourceLine, Shell: "bash", First: true},
	}
	if e.Exists(home(".bash_profile")) {
		files = append(files, File{Path: home(".bash_profile"), Kind: KindSourceLine, Shell: "bash"})
	}
	if e.GOOS == "darwin" || e.Exists(home(".zshenv")) || e.Exists(e.unix("usr", "bin", "zsh")) || e.Exists(e.unix("bin", "zsh")) {
		files = append(files, File{Path: home(".zshenv"), Kind: KindSourceLine, Shell: "zsh"})
	}
	if dir := home(".config", "fish"); e.Exists(dir) {
		files = append(files, File{Path: filepath.Join(dir, "conf.d", "paperboat-env.fish"), Kind: KindFishExports})
	}
	return files
}

// MachineWide reports whether this scope reaches every user and the system services (root or an
// administrator installed it); otherwise it reaches only this user's shells and pb exec/ssh.
func (e Env) MachineWide() bool { return e.Home == "" }

// Reach says in words which processes get the values of this scope, for pb's messages.
func (e Env) Reach() string {
	if e.MachineWide() {
		switch {
		case e.GOOS == "windows":
			return "every new process on this machine (machine environment)"
		case e.GOOS == "darwin":
			return "every user's shells, pb exec/ssh and launchd daemons started after the install"
		case e.Systemd():
			return "every user's shells and sessions, pb exec/ssh and systemd services"
		}
		return "every user's shells and sessions and pb exec/ssh"
	}
	switch {
	case e.GOOS == "windows":
		return "this user's new processes (user environment), not services or other users"
	}
	return "this user's shells and pb exec/ssh, not services or other users"
}

// reserved names are never set machine-wide: they would break every process, not add a value.
var reserved = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true, "PWD": true, "TERM": true,
	"LANG": true, "TZ": true, "MAIL": true, "IFS": true, "ENV": true, "BASH_ENV": true, "PS1": true,
	"SYSTEMROOT": true, "WINDIR": true, "COMSPEC": true, "PATHEXT": true, "TEMP": true, "TMP": true,
	"USERPROFILE": true, "APPDATA": true, "LOCALAPPDATA": true, "PROGRAMDATA": true, "PROGRAMFILES": true,
	"NOTIFY_SOCKET": true, "LISTEN_FDS": true, "LISTEN_PID": true, "XDG_RUNTIME_DIR": true,
}

// windowsReserved is Windows' own machine environment: overwriting or later deleting these breaks a
// Windows machine. Elsewhere they are ordinary names (an app's OS or USERNAME).
var windowsReserved = map[string]bool{
	"PSMODULEPATH": true, "OS": true, "NUMBER_OF_PROCESSORS": true, "PROCESSOR_ARCHITECTURE": true,
	"PROCESSOR_IDENTIFIER": true, "PROCESSOR_LEVEL": true, "PROCESSOR_REVISION": true, "USERNAME": true,
	"DRIVERDATA": true, "ALLUSERSPROFILE": true, "COMMONPROGRAMFILES": true, "PUBLIC": true, "SYSTEMDRIVE": true,
	"PROGRAMW6432": true, "COMMONPROGRAMW6432": true, "USERDOMAIN": true, "COMPUTERNAME": true,
}

// filter is Filter plus this OS's own reserved names.
func (e Env) filter(values map[string]string) map[string]string {
	out := Filter(values)
	if e.GOOS == "windows" {
		for name := range out {
			if windowsReserved[strings.ToUpper(name)] {
				delete(out, name)
			}
		}
	}
	return out
}

// Settable reports whether a recipe value may be set machine-wide.
func Settable(name, value string) bool {
	upper := strings.ToUpper(name)
	return envname.Valid(name) && !reserved[upper] && !strings.HasPrefix(upper, "LD_") && !strings.HasPrefix(upper, "DYLD_") &&
		!strings.HasPrefix(upper, "PAPERBOAT_") && !strings.ContainsRune(value, 0)
}

// Filter keeps the settable values.
func Filter(values map[string]string) map[string]string {
	out := map[string]string{}
	for name, value := range values {
		if Settable(name, value) {
			out[name] = value
		}
	}
	return out
}

func sortedNames(values map[string]string) []string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ShellQuote is a POSIX single-quoted literal.
func ShellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'" }

func fishQuote(value string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(value) + "'"
}

const header = "# Paperboat: this machine's recipe ENV. Rewritten by the Paperboat daemon; `pb uninstall` removes it.\n"

// Render is the content of an owned file, or the managed lines of a shared one.
func (e Env) Render(file File, values map[string]string) string {
	var b strings.Builder
	switch file.Kind {
	case KindShellExports:
		b.WriteString(header)
		for _, name := range sortedNames(values) {
			b.WriteString("export " + name + "=" + ShellQuote(values[name]) + "\n")
		}
	case KindFishExports:
		b.WriteString(header)
		for _, name := range sortedNames(values) {
			b.WriteString("set -gx " + name + " " + fishQuote(values[name]) + "\n")
		}
	case KindSourceLine:
		path := ShellQuote(e.ExportsPath())
		return "[ -r " + path + " ] && . " + path + " " + Marker
	case KindEnvironmentBlock:
		// pam_env takes the rest of the line and strips one pair of quotes; a value it cannot carry
		// (line break, double quote) reaches those sessions through the shells and services instead.
		b.WriteString(BlockBegin + "\n")
		for _, name := range sortedNames(values) {
			if v := values[name]; !strings.ContainsAny(v, "\"\r\n") {
				b.WriteString(name + "=\"" + v + "\"\n")
			}
		}
		b.WriteString(BlockEnd + "\n")
	case KindSystemd:
		b.WriteString(header + "[Manager]\n")
		if len(values) > 0 {
			b.WriteString("DefaultEnvironment=")
			for i, name := range sortedNames(values) {
				if i > 0 {
					b.WriteString(" ")
				}
				b.WriteString(SystemdQuote(name + "=" + values[name]))
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

// SystemdQuote is one double-quoted word of a systemd setting with C escapes (systemd unquotes and
// unescapes DefaultEnvironment).
func SystemdQuote(word string) string {
	return "\"" + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`).Replace(word) + "\""
}

// ReadRecord reads the machine record.
func (e Env) ReadRecord() (Record, error) {
	if e.Home != "" { // root's machine-wide install wins, even one made after this user's own copy
		system := e
		system.Home = ""
		if machine, err := system.ownRecord(); err == nil {
			return machine, nil
		}
	}
	return e.ownRecord()
}

// ownRecord is this scope's record only: Install and Remove never act on the other scope's files.
func (e Env) ownRecord() (Record, error) {
	var record Record
	file, err := os.Open(e.RecordPath())
	if err != nil {
		return record, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 4<<20))
	if err != nil {
		return record, err
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return record, err
	}
	if record.Schema != RecordSchema {
		return record, errors.New("invalid machine ENV record")
	}
	record.Values = e.filter(record.Values)
	pending := map[string]string{}
	for _, name := range record.PendingUnset {
		pending[name] = ""
	}
	record.PendingUnset = sortedNames(e.filter(pending))
	return record, nil
}

// Values are the machine's recipe values as NAME=value, for pb's own launches; empty when the
// machine-wide ENV is not installed.
func (e Env) Values() []string {
	record, err := e.ReadRecord()
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(record.Values))
	for _, name := range sortedNames(record.Values) {
		out = append(out, name+"="+record.Values[name])
	}
	return out
}

// AddMissing appends each NAME=value of extra whose name values does not set.
func AddMissing(values, extra []string) []string {
	seen := map[string]bool{}
	for _, entry := range values {
		name, _, _ := strings.Cut(entry, "=")
		seen[name] = true
	}
	for _, entry := range extra {
		if name, _, _ := strings.Cut(entry, "="); !seen[name] {
			values = append(values, entry)
		}
	}
	return values
}

// RemoveBlock takes the managed block out of content.
func RemoveBlock(content string) (string, bool) {
	begin := lineIndex(content, BlockBegin, 0)
	if begin < 0 {
		return content, false
	}
	// Markers count only as whole lines: a value that contains the end marker text sits inside a
	// NAME="..." line and must not end the block early (the rest would stay in /etc/environment).
	end := lineIndex(content, BlockEnd, begin+len(BlockBegin))
	if end < 0 {
		return content[:begin], true
	}
	end += len(BlockEnd)
	if end < len(content) && content[end] == '\n' {
		end++
	}
	return content[:begin] + content[end:], true
}

// lineIndex is the offset of the first line at or after from that is exactly line (a trailing \r
// allowed), or -1.
func lineIndex(content, line string, from int) int {
	for i := from; i <= len(content); {
		j := strings.Index(content[i:], line)
		if j < 0 {
			return -1
		}
		at := i + j
		after := at + len(line)
		startsLine := at == 0 || content[at-1] == '\n'
		endsLine := after == len(content) || content[after] == '\n' || content[after] == '\r'
		if startsLine && endsLine {
			return at
		}
		i = at + 1
	}
	return -1
}

// RemoveMarkedLines takes the recipe source lines (ending with Marker) out of content.
func RemoveMarkedLines(content string) (string, int) {
	lines := strings.SplitAfter(content, "\n")
	kept := make([]string, 0, len(lines))
	found := 0
	for _, line := range lines {
		// Only the recipe's "[ -r … ] && . …" line: a user's own `pb env hook` line in ~/.bashrc has the
		// same marker and is not ours.
		if strings.HasPrefix(line, "[ -r ") && strings.HasSuffix(strings.TrimRight(line, "\r\n"), Marker) {
			found++
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, ""), found
}
