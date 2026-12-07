//go:build !windows

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

// A normal-user install puts pb in ~/.local/bin, which many shells do not have on PATH: the first user to run the
// curl installer got "zsh: command not found: pb" (2026.12.01.1). Like uv, rustup and bun, pb install adds the
// directory to the user's shell startup files in one marked block that pb uninstall removes again. PB_NO_MODIFY_PATH=1
// or `pb install --no-modify-path` (install.sh --no-modify-path) leaves them alone.
const (
	shellPathBegin = "# >>> paperboat >>>"
	shellPathEnd   = "# <<< paperboat <<<"
	fishPathFile   = "paperboat.fish"
)

// shellPathPlan names the startup files to carry the block, for this OS. zsh: ~/.zshrc, and ~/.zprofile when it
// exists. bash: ~/.bashrc on Linux, and the login file bash reads (~/.bash_profile, else ~/.bash_login, else ~/.profile).
// fish: conf.d/paperboat.fish when fish is set up.
func shellPathPlan(home, goos string) (posix []string, fish string) {
	exists := func(path string) bool { _, err := os.Lstat(path); return err == nil }
	posix = append(posix, filepath.Join(home, ".zshrc"))
	if exists(filepath.Join(home, ".zprofile")) {
		posix = append(posix, filepath.Join(home, ".zprofile"))
	}
	if goos == "linux" {
		posix = append(posix, filepath.Join(home, ".bashrc"))
	}
	// bash -l reads the first of these that exists and no other.
	login := filepath.Join(home, ".profile")
	for _, name := range []string{".bash_profile", ".bash_login"} {
		if exists(filepath.Join(home, name)) {
			login = filepath.Join(home, name)
			break
		}
	}
	posix = append(posix, login)
	if exists(filepath.Join(home, ".config", "fish")) {
		fish = filepath.Join(home, ".config", "fish", "conf.d", fishPathFile)
	}
	return posix, fish
}

// shellQuote single-quotes a path for a POSIX shell, including any single quotes it holds.
func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }

func posixPathBlock(directory string) string {
	quoted := shellQuote(directory)
	return shellPathBegin + "\n" +
		"case \":${PATH}:\" in *:" + quoted + ":*) ;; *) export PATH=" + quoted + "\":${PATH}\" ;; esac\n" +
		shellPathEnd + "\n"
}

func fishPathBlock(directory string) string {
	return shellPathBegin + "\n" + "fish_add_path -g " + shellQuote(directory) + "\n" + shellPathEnd + "\n"
}

// removeShellPathBlock returns content without pb's marked block(s) and whether one was there.
func removeShellPathBlock(content string) (string, bool) {
	lines := strings.SplitAfter(content, "\n")
	kept := make([]string, 0, len(lines))
	inside, found := false, false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == shellPathBegin:
			inside, found = true, true
		case inside && trimmed == shellPathEnd:
			inside = false
		case !inside:
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, ""), found
}

// existingFile is how to rewrite path: its permission bits and owner kept (a rewrite by root leaves the user's
// file theirs; a user replaces a file they can write as their own), or 0644 and the writer's owner for a file this run creates.
func existingFile(path string) (atomicfile.Options, error) {
	options := atomicfile.Options{Mode: 0o644, OwnerUID: -1, OwnerGID: -1}
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return options, nil
	}
	if err != nil {
		return options, err
	}
	options.Mode = info.Mode().Perm()
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && os.Geteuid() == 0 && int(stat.Uid) != 0 {
		options.OwnerUID, options.OwnerGID = int(stat.Uid), int(stat.Gid)
	}
	return options, nil
}

// writeShellPathBlock puts block in path once, replacing an older pb block; reports whether the file changed.
// A symlinked startup file (a dotfiles checkout) is edited at its target.
func writeShellPathBlock(path, block string) (bool, error) {
	target := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		target = resolved
	}
	options, err := existingFile(target)
	if err != nil {
		return false, err
	}
	data, err := os.ReadFile(target)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if strings.Contains(string(data), block) {
		return false, nil
	}
	kept, _ := removeShellPathBlock(string(data))
	next := kept
	if next != "" && !strings.HasSuffix(next, "\n") {
		next += "\n"
	}
	if next != "" {
		next += "\n"
	}
	next += block
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return false, err
	}
	return true, atomicfile.Write(target, []byte(next), options)
}

// pathListHas reports whether directory is an entry of the PATH value.
func pathListHas(path, directory string) bool {
	for _, entry := range filepath.SplitList(path) {
		if filepath.Clean(entry) == directory {
			return true
		}
	}
	return false
}

// addInstallDirToShellPath adds directory to the user's shell startup files unless it is already on PATH, the user
// opted out, or this is root. It returns the files that now carry the block (changed or already there).
func addInstallDirToShellPath(home, directory, path string, uid int, optOut bool) ([]string, error) {
	if optOut || uid == 0 || home == "" || directory == "" || pathListHas(path, directory) {
		return nil, nil
	}
	posix, fish := shellPathPlan(home, runtime.GOOS)
	var written []string
	var failures []error
	for _, rc := range posix {
		if _, err := writeShellPathBlock(rc, posixPathBlock(directory)); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", rc, err))
			continue
		}
		written = append(written, rc)
	}
	if fish != "" {
		if _, err := writeShellPathBlock(fish, fishPathBlock(directory)); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", fish, err))
		} else {
			written = append(written, fish)
		}
	}
	return written, errors.Join(failures...)
}

// removeShellPathBlocks takes pb's block out of every startup file it may have written, and the fish file.
func removeShellPathBlocks(home string) ([]string, error) {
	var removed []string
	var failures []error
	candidates := []string{".zshrc", ".zprofile", ".bashrc", ".bash_profile", ".profile"}
	for _, name := range candidates {
		rc := filepath.Join(home, name)
		target, err := filepath.EvalSymlinks(rc)
		if err != nil {
			continue
		}
		data, err := os.ReadFile(target)
		if err != nil {
			continue
		}
		kept, found := removeShellPathBlock(string(data))
		if !found {
			continue
		}
		options, err := existingFile(target)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", rc, err))
			continue
		}
		kept = strings.TrimSuffix(kept, "\n\n") + map[bool]string{true: "\n", false: ""}[strings.HasSuffix(kept, "\n\n")]
		if err := atomicfile.Write(target, []byte(kept), options); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", rc, err))
			continue
		}
		removed = append(removed, rc)
	}
	fish := filepath.Join(home, ".config", "fish", "conf.d", fishPathFile)
	if data, err := os.ReadFile(fish); err == nil {
		if _, found := removeShellPathBlock(string(data)); found {
			if err := os.Remove(fish); err != nil {
				failures = append(failures, err)
			} else {
				removed = append(removed, fish)
			}
		}
	}
	return removed, errors.Join(failures...)
}
