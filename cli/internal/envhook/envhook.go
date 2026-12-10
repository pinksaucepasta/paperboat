// Package envhook owns the shell startup files `pb env hook --install` writes one marked line into, and the removal
// of that line (pb env hook --uninstall, pb uninstall, and the login user's home cleanup when root uninstalls).
package envhook

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

// Marker ends the one line `pb env hook --install` owns in a shell rc
// file; --uninstall removes exactly the lines that end with it.
const Marker = "# paperboat-env-hook"

var Shells = []string{"bash", "zsh", "fish"}

// PowerShell is the one Windows shell with a hook. cmd.exe has none: its
// quoting cannot carry arbitrary values (`"`, `%`, `&` and newlines break out of
// set "NAME=value"), conda and clink only use AutoRun for fixed code, never for
// secrets; `pb env run -- cmd` hands values to the process without a parser.
const PowerShell = "powershell"

// ShellsHere are the shells the hook supports on this OS.
func ShellsHere() []string {
	if runtime.GOOS == "windows" {
		return []string{PowerShell}
	}
	return Shells
}

// RCFiles are the startup files a shell reads; PowerShell has one per
// edition (CurrentUserAllHosts of Windows PowerShell 5.1 and PowerShell 7).
func RCFiles(home, shell string) []string {
	if shell == PowerShell {
		docs := DocumentsDir(home)
		return []string{filepath.Join(docs, "WindowsPowerShell", "profile.ps1"), filepath.Join(docs, "PowerShell", "profile.ps1")}
	}
	return []string{RCFile(home, shell)}
}

func RCFile(home, shell string) string {
	switch shell {
	case "zsh":
		return filepath.Join(home, ".zshenv")
	case "fish":
		return filepath.Join(home, ".config", "fish", "config.fish")
	}
	return filepath.Join(home, ".bashrc")
}

func RemoveLines(content string) (string, int) {
	lines := strings.SplitAfter(content, "\n")
	kept := make([]string, 0, len(lines))
	found := 0
	for _, line := range lines {
		// A "[ -r … ] && . …" line is the recipe ENV's (systemenv), not this hook's.
		if !strings.HasPrefix(line, "[ -r ") && strings.HasSuffix(strings.TrimRight(line, "\r\n"), Marker) {
			found++
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, ""), found
}

func AllRCFiles(home string) []string {
	var files []string
	for _, shell := range ShellsHere() {
		files = append(files, RCFiles(home, shell)...)
	}
	return files
}

// RemoveFromRCFiles takes pb's hook lines out of every startup file a
// supported shell here reads, keeping every other byte. A symlinked startup
// file (a dotfiles checkout) is edited at its target and stays a link.
func RemoveFromRCFiles(home string) ([]string, error) {
	removed := []string{}
	var failures []error
	for _, rc := range AllRCFiles(home) {
		changed, err := removeFromRCFile(home, rc)
		if err != nil {
			failures = append(failures, fmt.Errorf("update %s: %w", rc, err))
		} else if changed {
			removed = append(removed, rc)
		}
	}
	return removed, errors.Join(failures...)
}

func removeFromRCFile(home, rc string) (bool, error) {
	target, err := filepath.EvalSymlinks(rc)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return false, err
	}
	kept, found := RemoveLines(string(data))
	if found == 0 {
		return false, nil
	}
	info, err := os.Stat(target)
	if err != nil {
		return false, err
	}
	uid, gid, err := rcOwner(home, info)
	if err != nil {
		return false, err
	}
	return true, atomicfile.Write(target, []byte(kept), atomicfile.Options{Mode: info.Mode().Perm(), OwnerUID: uid, OwnerGID: gid})
}
