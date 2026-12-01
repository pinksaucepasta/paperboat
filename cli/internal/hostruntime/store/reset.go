package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// resetPrefix names the one kept copy of a runtime state database that was set aside.
const resetPrefix = "state.db.reset-"

// ErrStateReset marks a runtime state database that was set aside because it failed validation (an older
// release's schema, or corruption); a fresh store was started. It is reported, not a crash.
var ErrStateReset = errors.New("runtime state was reset: the previous database failed validation and was set aside")

// OpenResetting opens the runtime state store. When the existing database fails schema validation or is corrupt
// it is moved aside as state.db.reset-<UTC time> (replacing an earlier copy, so one is kept), together with its
// WAL and shared-memory files, and a fresh store is opened. The store holds only rebuildable runtime state
// (sessions, their output, operation results, file transfers); machine identity and credentials live elsewhere
// (identitystore, the credential store) and are never touched. 2026.12.01.1: a Mac with a 2026.11.19 store
// ("Remove table input_decisions") made the new hostd exit at start, so install rolled back and every retry failed.
//
// reset is the set-aside path ("" when nothing was reset).
func OpenResetting(ctx context.Context, config Config, now func() time.Time) (store *Store, reset string, err error) {
	store, err = Open(ctx, config)
	if err == nil || !errors.Is(err, ErrCorrupt) || !filepath.IsAbs(config.Root) {
		return store, "", err
	}
	path := filepath.Join(config.Root, "state.db")
	if info, statErr := os.Lstat(path); statErr != nil || !info.Mode().IsRegular() {
		return nil, "", err // not a plain database file: refuse as before
	}
	if now == nil {
		now = time.Now
	}
	if entries, readErr := os.ReadDir(config.Root); readErr == nil {
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), resetPrefix) {
				_ = os.Remove(filepath.Join(config.Root, entry.Name()))
			}
		}
	}
	reset = filepath.Join(config.Root, resetPrefix+now().UTC().Format("20060102T150405Z"))
	if renameErr := os.Rename(path, reset); renameErr != nil {
		return nil, "", errors.Join(err, renameErr)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, statErr := os.Lstat(path + suffix); statErr == nil {
			_ = os.Rename(path+suffix, reset+suffix)
		}
	}
	store, err = Open(ctx, config)
	if err != nil {
		return nil, reset, err
	}
	return store, reset, nil
}
