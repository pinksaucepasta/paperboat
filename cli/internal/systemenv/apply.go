package systemenv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/filelock"
)

// lockWait bounds how long a change waits for another Paperboat process changing the same ENV (the
// daemon's refresh, `pb env run`'s decline, an uninstall); a variable so tests can wait less.
var lockWait = 30 * time.Second

var errBusy = errors.New("another Paperboat process is changing the machine ENV; try again")

// locked runs change holding the cross-process lock of this scope's record, so the files, the record
// and the service manager change as one step. The kernel drops the lock if the holder dies.
func (e Env) locked(change func() ([]string, error)) (changed []string, err error) {
	path := e.lockPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("lock the machine ENV: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), lockWait)
	defer cancel()
	release, lockErr := filelock.Lock(ctx, path)
	if errors.Is(lockErr, context.DeadlineExceeded) {
		return nil, errBusy
	}
	if lockErr != nil {
		return nil, fmt.Errorf("lock the machine ENV: %w", lockErr)
	}
	defer func() {
		if releaseErr := release(); releaseErr != nil {
			err = errors.Join(err, fmt.Errorf("unlock the machine ENV: %w", releaseErr))
		}
	}()
	return change()
}

// Manager hands values to the OS service manager for services started from now on: systemd
// set-environment (with the drop-in for boots), launchctl setenv (re-applied at boot by the daemon),
// or the Windows machine environment plus WM_SETTINGCHANGE. Running services keep their environment
// until they restart; nothing is restarted.
type Manager interface {
	Set(values map[string]string) error
	Unset(names []string) error
}

// foreignChecker is a Manager that can tell a name someone else set (the Windows machine environment:
// Windows' own or an administrator's value). Install never takes such a name over, so a later removal
// never deletes it.
type foreignChecker interface {
	Foreign(name string) bool
}

// matchingUnsetter is a Manager that can compare before it deletes (the Windows machine environment): a value an
// administrator changed after we set it is theirs and stays. systemd and launchd cannot compare.
type matchingUnsetter interface {
	UnsetMatching(values map[string]string) error
}

// unset takes names out of the manager; values holds what we set for each.
func unset(manager Manager, values map[string]string, names []string) error {
	if m, ok := manager.(matchingUnsetter); ok {
		ours := make(map[string]string, len(names))
		for _, name := range names {
			ours[name] = values[name]
		}
		return m.UnsetMatching(ours)
	}
	return manager.Unset(names)
}

func (e Env) lockPath() string { return e.RecordPath() + ".lock" }

// Install writes every file with values and hands them to the service manager; names the last install
// set that values no longer has are unset everywhere. Safe to run again: unchanged files are not
// rewritten.
func (e Env) Install(values map[string]string, manager Manager) ([]string, error) {
	return e.locked(func() ([]string, error) { return e.install(values, manager) })
}

func (e Env) install(values map[string]string, manager Manager) ([]string, error) {
	values = e.Filter(values)
	previous, _ := e.ownRecord()
	var foreign []string
	if checker, ok := manager.(foreignChecker); ok {
		// The Windows environment ignores case: a name an earlier install set in other case is still ours.
		ours := map[string]bool{}
		for name := range previous.Values {
			ours[strings.ToUpper(name)] = true
		}
		for name := range values {
			if !ours[strings.ToUpper(name)] && checker.Foreign(name) {
				delete(values, name)
				foreign = append(foreign, name)
			}
		}
		sort.Strings(foreign)
	}
	files := e.Files()
	written := make([]string, 0, len(files))
	var failures []error
	for _, file := range files {
		if err := e.writeFile(file, values); err != nil {
			failures = append(failures, fmt.Errorf("update %s: %w", file.Path, err))
			continue
		}
		written = append(written, file.Path)
	}
	// Files an earlier install wrote that this OS layout no longer lists (a shell removed).
	for _, path := range previous.Files {
		if !contains(written, path) {
			if _, err := e.removeFile(path, ownedPath(path)); err != nil {
				failures = append(failures, fmt.Errorf("update %s: %w", path, err))
			}
		}
	}
	// The record comes before the service manager: Remove unsets only the names the record lists, so a
	// value the manager got without a record would outlive the uninstall (launchd keeps it until reboot).
	body, err := json.Marshal(Record{Schema: RecordSchema, Files: written, Values: values})
	if err == nil {
		_, err = writeIfChanged(e.RecordPath(), body, e.fileMode())
	}
	if err != nil {
		failures = append(failures, fmt.Errorf("record the machine ENV: %w", err))
		return written, errors.Join(failures...)
	}
	if manager != nil {
		var removed []string
		for name := range previous.Values {
			if _, ok := values[name]; !ok {
				removed = append(removed, name)
			}
		}
		sort.Strings(removed)
		if len(removed) > 0 {
			if err := unset(manager, previous.Values, removed); err != nil {
				failures = append(failures, fmt.Errorf("unset removed names in the service manager: %w", err))
			}
		}
		if err := manager.Set(values); err != nil {
			failures = append(failures, fmt.Errorf("set the values in the service manager: %w", err))
		}
	}
	if len(foreign) > 0 {
		failures = append(failures, fmt.Errorf("left %s alone: already set in the machine environment by Windows or an administrator; rename it in the vault", strings.Join(foreign, ", ")))
	}
	return written, errors.Join(failures...)
}

// Remove takes the ENV out of every file, the service manager and the record; it reports the files it
// changed.
func (e Env) Remove(manager Manager) ([]string, error) {
	return e.locked(func() ([]string, error) { return e.remove(manager, nil) })
}

// Uninstall removes everything like Remove and then the lock file itself (after releasing it: Windows
// cannot delete an open file), for `pb uninstall` alone: a process already waiting on the deleted file
// and one creating a new one would not exclude each other, so every other change keeps the lock file.
func (e Env) Uninstall(manager Manager) ([]string, error) {
	removed, err := e.Remove(manager)
	if errors.Is(err, errBusy) {
		return removed, err
	}
	if lockErr := os.Remove(e.lockPath()); lockErr != nil && !errors.Is(lockErr, fs.ErrNotExist) {
		err = errors.Join(err, fmt.Errorf("remove %s: %w", e.lockPath(), lockErr))
	}
	// Remove pruned the data directory while the lock file was still in it; now it can be empty.
	if pruneErr := e.PruneDir(); pruneErr != nil {
		err = errors.Join(err, fmt.Errorf("remove %s: %w", e.dataDir(), pruneErr))
	}
	return removed, err
}

// Decline removes everything like Remove and records that the recipe has no machine-wide ENV, so
// `pb env run` does not wait for values that will never come. The record is replaced, never missing
// in between. Uninstall removes the record.
func (e Env) Decline(manager Manager) ([]string, error) {
	body, err := json.Marshal(Record{Schema: RecordSchema, Files: []string{}, Values: map[string]string{}})
	if err != nil {
		return nil, err
	}
	return e.locked(func() ([]string, error) { return e.remove(manager, body) })
}

// remove takes the ENV out of every file and the service manager, then deletes the record or, with
// record set, replaces it.
func (e Env) remove(manager Manager, record []byte) ([]string, error) {
	previous, _ := e.ownRecord()
	paths := []string{}
	owned := map[string]bool{}
	for _, file := range e.Files() {
		paths = append(paths, file.Path)
		owned[file.Path] = file.Owned()
	}
	for _, path := range previous.Files {
		if !contains(paths, path) {
			paths = append(paths, path)
			owned[path] = ownedPath(path)
		}
	}
	removed := []string{}
	var failures []error
	for _, path := range paths {
		changed, err := e.removeFile(path, owned[path])
		if err != nil {
			failures = append(failures, fmt.Errorf("update %s: %w", path, err))
		} else if changed {
			removed = append(removed, path)
		}
	}
	if manager != nil && len(previous.Values) > 0 {
		if err := unset(manager, previous.Values, sortedNames(previous.Values)); err != nil {
			failures = append(failures, fmt.Errorf("unset the values in the service manager: %w", err))
		}
	}
	if record != nil {
		if wrote, err := writeIfChanged(e.RecordPath(), record, e.fileMode()); err != nil {
			failures = append(failures, fmt.Errorf("record the machine ENV: %w", err))
		} else if wrote {
			removed = append(removed, e.RecordPath())
		}
	} else if err := os.Remove(e.RecordPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		failures = append(failures, fmt.Errorf("remove %s: %w", e.RecordPath(), err))
	} else if err == nil {
		removed = append(removed, e.RecordPath())
	}
	if err := e.PruneDir(); err != nil {
		failures = append(failures, fmt.Errorf("remove %s: %w", e.dataDir(), err))
	}
	return removed, errors.Join(failures...)
}

// PruneDir removes the ENV's data directory (/etc/paperboat, ~/.config/paperboat, %ProgramData%\Paperboat) when
// writing the ENV left it empty, so an uninstall leaves no empty directory behind. A directory that still holds
// anything (the CLI's own config, a later install's files) is kept: os.Remove never recurses.
func (e Env) PruneDir() error {
	if info, err := os.Lstat(e.dataDir()); err != nil || !info.IsDir() {
		return nil // absent, or a link or file someone else made: never ours to remove
	}
	err := os.Remove(e.dataDir())
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if entries, readErr := os.ReadDir(e.dataDir()); readErr == nil && len(entries) > 0 {
		return nil // not empty: not ours to remove
	}
	return err
}

// Leftovers are the files that still carry the hook, and the record; empty after a clean uninstall.
func (e Env) Leftovers() []string {
	var left []string
	for _, file := range e.Files() {
		data, err := os.ReadFile(file.Path)
		if err != nil {
			continue
		}
		switch {
		case file.Owned():
			left = append(left, file.Path)
		case file.Kind == KindEnvironmentBlock:
			if _, found := RemoveBlock(string(data)); found {
				left = append(left, file.Path)
			}
		default:
			if _, found := RemoveMarkedLines(string(data)); found > 0 {
				left = append(left, file.Path)
			}
		}
	}
	if _, err := os.Lstat(e.RecordPath()); err == nil {
		left = append(left, e.RecordPath())
	}
	return left
}

func ownedPath(path string) bool {
	base := filepath.Base(path)
	return base == "paperboat-env.sh" || base == "paperboat-env.fish" || base == "paperboat-env.conf" || base == "env.sh"
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func (e Env) writeFile(file File, values map[string]string) error {
	switch file.Kind {
	case KindSourceLine:
		return writeSharedLine(file.Path, e.Render(file, values), file.First)
	case KindEnvironmentBlock:
		data, err := readRegular(file.Path)
		if err != nil {
			return err
		}
		kept, _ := RemoveBlock(string(data))
		if kept != "" && !strings.HasSuffix(kept, "\n") {
			kept += "\n"
		}
		_, err = writeIfChanged(file.Path, []byte(kept+e.Render(file, values)), modeOr(file.Path, 0o644))
		return err
	}
	_, err := writeIfChanged(file.Path, []byte(e.Render(file, values)), e.fileMode())
	return err
}

// fileMode: machine files are readable by every local user (they all get the values); a plain user's
// copy carries secrets in their home, so it is theirs alone.
func (e Env) fileMode() fs.FileMode {
	if e.Home != "" {
		return 0o600
	}
	return 0o644
}

// writeSharedLine puts line in a shared startup file once, first or last, keeping every other byte.
func writeSharedLine(path, line string, first bool) error {
	data, err := readRegular(path)
	if err != nil {
		return err
	}
	kept, _ := RemoveMarkedLines(string(data))
	var next string
	switch {
	case first:
		next = line + "\n" + kept
	case kept == "" || strings.HasSuffix(kept, "\n"):
		next = kept + line + "\n"
	default:
		next = kept + "\n" + line + "\n"
	}
	_, err = writeIfChanged(path, []byte(next), modeOr(path, 0o644))
	return err
}

func (e Env) removeFile(path string, owned bool) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() { // never follow a link planted in a system path
		return false, nil
	}
	if owned {
		return true, os.Remove(path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	kept, lines := RemoveMarkedLines(string(data))
	kept, block := RemoveBlock(kept)
	if lines == 0 && !block {
		return false, nil
	}
	return true, atomicfile.Write(path, []byte(kept), atomicfile.Options{Mode: info.Mode().Perm(), OwnerUID: -1, OwnerGID: -1})
}

// readRegular reads a file that may be missing; a symlink or other non-regular file is refused.
func readRegular(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file; left unchanged")
	}
	return os.ReadFile(path)
}

func modeOr(path string, fallback fs.FileMode) fs.FileMode {
	if info, err := os.Stat(path); err == nil {
		return info.Mode().Perm()
	}
	return fallback
}

// writeIfChanged reports whether it wrote: false when path already held data with mode.
func writeIfChanged(path string, data []byte, mode fs.FileMode) (bool, error) {
	if old, err := os.ReadFile(path); err == nil && string(old) == string(data) {
		if info, err := os.Stat(path); err == nil && (goruntime.GOOS == "windows" || info.Mode().Perm() == mode) {
			return false, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	return true, atomicfile.Write(path, data, atomicfile.Options{Mode: mode, OwnerUID: -1, OwnerGID: -1})
}
