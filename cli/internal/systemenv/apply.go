package systemenv

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/filelock"
)

// holdBudget bounds everything one change does at the service manager while it holds the lock (every
// Unset and Set call together); commandCap bounds one manager command; lockSlack is what a waiter gets on
// top. All variables so tests can use small ones.
var (
	holdBudget = 45 * time.Second
	commandCap = 10 * time.Second
	lockSlack  = 15 * time.Second
)

// lockWait is how long a change waits for another Paperboat process changing the same ENV (the daemon's
// refresh, `pb env run`'s decline, an uninstall). Derived from holdBudget, so a waiter always outlasts a
// holder that stays within its budget and the two cannot drift apart.
func lockWait() time.Duration { return holdBudget + lockSlack }

var errBusy = errors.New("another Paperboat process is changing the machine ENV; try again")

// errManagerSlow is a service manager that did not answer within the change's budget (or one command's
// cap). The record is written before the manager is called, so running the change again repeats the work.
var errManagerSlow = errors.New("the service manager did not answer in time; run the command again")

// budgetSpent is errManagerSlow once ctx (the change's budget) is over, nil before.
func budgetSpent(ctx context.Context) error {
	if ctx.Err() != nil {
		return errManagerSlow
	}
	return nil
}

// locked runs change holding the cross-process lock of this scope's record, so the files, the record
// and the service manager change as one step. The kernel drops the lock if the holder dies.
func (e Env) locked(change func(ctx context.Context) ([]string, error)) (changed []string, err error) {
	path := e.lockPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("lock the machine ENV: %w", err)
	}
	waitCtx, stopWaiting := context.WithTimeout(context.Background(), lockWait())
	defer stopWaiting()
	release, lockErr := filelock.Lock(waitCtx, path)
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
	// The budget starts once the lock is held: no manager call outlives it, so no holder outlasts a waiter.
	budget, cancel := context.WithTimeout(context.Background(), holdBudget)
	defer cancel()
	return change(budget)
}

// Manager hands values to the OS service manager for services started from now on: systemd
// set-environment (with the drop-in for boots), launchctl setenv (re-applied at boot by the daemon),
// or the Windows machine environment plus WM_SETTINGCHANGE. Running services keep their environment
// until they restart; nothing is restarted. Both calls stop with errManagerSlow when ctx, the change's
// budget, ends.
type Manager interface {
	Set(ctx context.Context, values map[string]string) error
	Unset(ctx context.Context, names []string) error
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
	// UnsetMatching deletes each name whose current value has one of its SHA-256 (hex) hashes.
	UnsetMatching(ctx context.Context, hashes map[string][]string) error
}

// unset takes the names of ours out of the manager; ours holds the SHA-256 of every value we may have set
// for each (a pending retry has only the hashes, so every caller compares by hash).
func unset(ctx context.Context, manager Manager, ours map[string][]string) error {
	if m, ok := manager.(matchingUnsetter); ok {
		return m.UnsetMatching(ctx, ours)
	}
	return manager.Unset(ctx, sortedNames(ours))
}

func (e Env) lockPath() string { return e.RecordPath() + ".lock" }

// Install writes every file with values and hands them to the service manager; names the last install
// set that values no longer has are unset everywhere. Safe to run again: unchanged files are not
// rewritten.
func (e Env) Install(values map[string]string, manager Manager) ([]string, error) {
	return e.locked(func(ctx context.Context) ([]string, error) { return e.install(ctx, values, manager) })
}

func (e Env) install(ctx context.Context, values map[string]string, manager Manager) ([]string, error) {
	values = e.Filter(values)
	previous, _ := e.ownRecord()
	managed := managedHashes(previous.Values, e.pendingUnset())
	var foreign []string
	if checker, ok := manager.(foreignChecker); ok {
		// The Windows environment ignores case: a name an earlier install set in other case is still ours.
		ours := map[string]bool{}
		for name := range managed {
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
	// What the manager may hold that values does not: the names values drops (unset below) and the earlier
	// values of the names it keeps (until Set returns nil, the manager may still hold one of them).
	dropped, earlier := map[string][]string{}, map[string][]string{}
	if manager != nil {
		for name, hashes := range managed {
			value, kept := values[name]
			if !kept {
				dropped[name] = hashes
			} else if old := slices.DeleteFunc(slices.Clone(hashes), func(h string) bool { return h == valueHash(value) }); len(old) > 0 {
				earlier[name] = old
			}
		}
		// Noted before anything changes; when that fails nothing does, so the next change still sees them.
		pending := maps.Clone(dropped)
		maps.Copy(pending, earlier)
		if len(pending) > 0 {
			if err := e.writePending(pending); err != nil {
				return nil, err
			}
		}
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
		left := map[string][]string{}
		if len(dropped) > 0 {
			if err := unset(ctx, manager, dropped); err != nil {
				failures = append(failures, fmt.Errorf("unset removed names in the service manager: %w", err))
				maps.Copy(left, dropped)
			}
		}
		if err := manager.Set(ctx, values); err != nil {
			failures = append(failures, fmt.Errorf("set the values in the service manager: %w", err))
			maps.Copy(left, earlier)
		}
		if err := e.settlePending(left); err != nil {
			failures = append(failures, err)
		}
	}
	if len(foreign) > 0 {
		failures = append(failures, fmt.Errorf("left %s alone: already set in the machine environment by Windows or an administrator; rename it in the vault", strings.Join(foreign, ", ")))
	}
	return written, errors.Join(failures...)
}

// Remove takes the ENV out of every file, the service manager and the record; it reports the files it
// changed. Names the manager does not unset stay in the pending file, so the next change unsets them
// again; the record and its values always go.
func (e Env) Remove(manager Manager) ([]string, error) {
	return e.locked(func(ctx context.Context) ([]string, error) { return e.remove(ctx, manager, nil) })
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
	// The lock file lived in the data directory until now: only here can it be empty.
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
	return e.locked(func(ctx context.Context) ([]string, error) { return e.remove(ctx, manager, body) })
}

// remove takes the ENV out of every file, deletes the record or, with record set, replaces it, then
// unsets the names in the service manager.
func (e Env) remove(ctx context.Context, manager Manager, record []byte) ([]string, error) {
	previous, _ := e.ownRecord()
	ours := managedHashes(previous.Values, e.pendingUnset())
	// Noted before anything changes; when that fails nothing does, so the record still lists them next time.
	if manager != nil && len(ours) > 0 {
		if err := e.writePending(ours); err != nil {
			return nil, err
		}
	}
	var failures []error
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
	for _, path := range paths {
		changed, err := e.removeFile(path, owned[path])
		if err != nil {
			failures = append(failures, fmt.Errorf("update %s: %w", path, err))
		} else if changed {
			removed = append(removed, path)
		}
	}
	// The record and its values go before the manager call: `pb env run` reads it without the lock, and
	// the call may take the whole budget (or the machine may stop) while the pending file keeps the names.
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
	if manager != nil {
		left := map[string][]string{}
		if len(ours) > 0 {
			if err := unset(ctx, manager, ours); err != nil {
				failures = append(failures, fmt.Errorf("unset the values in the service manager: %w", err))
				left = ours
			}
		}
		if err := e.settlePending(left); err != nil {
			failures = append(failures, err)
		}
	}
	return removed, errors.Join(failures...)
}

// maxPendingHashes bounds the values remembered per name: a manager that keeps failing while the vault keeps
// changing would otherwise grow the list without end. The oldest is kept (hashes pile up only while Set
// fails, so it is the value the manager last took, the likeliest still there) with the newest after it.
const maxPendingHashes = 8

// managedHashes are the names the service manager may hold, each with the SHA-256 of every value we may have
// set there: the pending file's and the record's (newest last).
func managedHashes(values map[string]string, pending map[string][]string) map[string][]string {
	out := map[string][]string{}
	for name, hashes := range pending {
		out[name] = slices.Clone(hashes)
	}
	for name, value := range values {
		if hash := valueHash(value); !slices.Contains(out[name], hash) {
			out[name] = append(out[name], hash)
		}
	}
	for name, hashes := range out {
		if len(hashes) > maxPendingHashes {
			out[name] = append([]string{hashes[0]}, hashes[len(hashes)-maxPendingHashes+1:]...)
		}
	}
	return out
}

func valueHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// PendingPath holds what the service manager may still hold after a refused or slow change: each name with
// the SHA-256 of every value we may have set, never a value. Apart from the record, so no reader of the
// record mistakes it for an install.
func (e Env) PendingPath() string { return e.RecordPath() + ".pending" }

// pendingUnset reads the pending names; a missing, corrupt or non-regular file (a FIFO would block a root
// process, a link would redirect it) is none, and the next write replaces it. An entry with a name Install
// would not set, no hashes, too many, or one that is not SHA-256 hex is dropped.
func (e Env) pendingUnset() map[string][]string {
	if info, err := os.Lstat(e.PendingPath()); err != nil || !info.Mode().IsRegular() {
		return nil
	}
	file, err := os.Open(e.PendingPath())
	if err != nil {
		return nil
	}
	defer file.Close()
	var pending map[string][]string
	if json.NewDecoder(io.LimitReader(file, 4<<20)).Decode(&pending) != nil {
		return nil
	}
	for name, hashes := range pending {
		bad := len(e.Filter(map[string]string{name: ""})) == 0 || len(hashes) == 0 || len(hashes) > maxPendingHashes ||
			slices.ContainsFunc(hashes, func(h string) bool { _, err := hex.DecodeString(h); return err != nil || len(h) != sha256.Size*2 })
		if bad {
			delete(pending, name)
		}
	}
	return pending
}

// writePending writes the pending file 0600 in every scope: it is pb's own bookkeeping, no other user reads it.
func (e Env) writePending(pending map[string][]string) error {
	body, err := json.Marshal(pending)
	if info, statErr := os.Lstat(e.PendingPath()); statErr == nil && !info.Mode().IsRegular() {
		err = errors.Join(err, os.Remove(e.PendingPath())) // writeIfChanged would read it, atomicfile refuses it
	}
	if err == nil {
		_, err = writeIfChanged(e.PendingPath(), body, 0o600)
	}
	if err != nil {
		return fmt.Errorf("note the names to unset: %w", err)
	}
	return nil
}

// settlePending leaves exactly left in the pending file: deleted once the manager may hold nothing more.
func (e Env) settlePending(left map[string][]string) error {
	if len(left) > 0 {
		return e.writePending(left)
	}
	if err := os.Remove(e.PendingPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", e.PendingPath(), err)
	}
	return nil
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
	for _, path := range []string{e.RecordPath(), e.PendingPath()} {
		if _, err := os.Lstat(path); err == nil {
			left = append(left, path)
		}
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
