package rootupdate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
)

var (
	// ErrFileSystemTimeout: the supplied file's file system did not answer before the update's deadline (a stalled
	// FUSE or network mount). The update gave up and released its lock; nothing installed changed.
	ErrFileSystemTimeout = errors.New("the file's file system did not answer in time; copy it to a local disk and run the command again")
	// ErrSuppliedStuck: a reader of an earlier supplied file is still blocked in its file system, so no other is
	// started (at most one at a time). It lasts until that file system answers or the service restarts (walkTrusted's
	// known limit: a mount made after the mount table was read).
	ErrSuppliedStuck = errors.New("an earlier pb update --from is still waiting for its file's file system; copy the file to a local disk and run the command again once that file system answers, or restart the Paperboat service")
)

// openSuppliedFile is openSupplied and readSupplied what the copy reads the opened file through; tests replace them
// to stall an open or a read.
var (
	openSuppliedFile = openSupplied
	readSupplied     = func(file *os.File) io.Reader { return file }
)

// snapshot is what copySupplied made: a private copy of the supplied file and its digest, or why it could not.
type snapshot struct {
	path, digest string
	err          error
}

// copyStates of one snapshotSupplied call: the worker delivers its result, or the update gives up on it first.
const (
	copyRunning int32 = iota
	copyDelivered
	copyAbandoned
)

// snapshotSupplied copies the supplied file at path into a new file in dir (copySupplied: the custody-checked
// handle, a regular file of 1 byte to limit) before ctx's deadline; everything after works on that local copy. The
// open, the checks and every read run in one worker goroutine, because Go cannot cancel an open or read blocked in a
// FUSE or network file system. On the deadline the update returns ErrFileSystemTimeout (on a cancel, the context's
// error) and its lock is released; the
// worker holds only its own handle and copy, which it closes and removes when the file system finally answers. Until
// then u.stuckReader refuses further supplied installs (ErrSuppliedStuck): at most one abandoned worker.
func (u *Updater) snapshotSupplied(ctx context.Context, path, dir string, limit int64) (string, string, error) {
	if !u.stuckReader.CompareAndSwap(false, true) {
		return "", "", ErrSuppliedStuck
	}
	var state atomic.Int32
	done := make(chan snapshot, 1)
	go func() {
		staged, digest, err := copySupplied(ctx, path, dir, limit)
		if state.CompareAndSwap(copyRunning, copyDelivered) {
			done <- snapshot{path: staged, digest: digest, err: err}
			return
		}
		if err == nil {
			os.Remove(staged)
		}
		u.stuckReader.Store(false)
	}()
	select {
	case result := <-done:
		u.stuckReader.Store(false)
		return delivered(ctx, result)
	case <-ctx.Done():
		if state.CompareAndSwap(copyRunning, copyAbandoned) {
			return "", "", endedError(ctx)
		}
		result := <-done // delivered just now: the file system did answer
		u.stuckReader.Store(false)
		return delivered(ctx, result)
	}
}

// delivered hands over a finished copy unless the request ended meanwhile: a copy completed at the deadline is
// removed, not passed on to checks that would fail on the ended context with a misleading reason.
func delivered(ctx context.Context, result snapshot) (string, string, error) {
	if ctx.Err() != nil {
		if result.err == nil {
			os.Remove(result.path)
		}
		return "", "", endedError(ctx)
	}
	return result.path, result.digest, result.err
}

// endedError: the update's deadline passing is the file system not answering (ErrFileSystemTimeout); a cancel is the
// caller's own and is returned as is.
func endedError(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ErrFileSystemTimeout
	}
	return ctx.Err()
}

// copySupplied copies the file at path into a staging file in dir from the one handle it checked.
func copySupplied(ctx context.Context, path, dir string, limit int64) (string, string, error) {
	if !filepath.IsAbs(path) {
		return "", "", fmt.Errorf("%w: the path is not absolute", ErrInvalidSupplied)
	}
	file, err := openSuppliedFile(path)
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", ErrInvalidSupplied, withoutPath(err))
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", ErrInvalidSupplied, withoutPath(err))
	}
	if !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > limit {
		return "", "", fmt.Errorf("%w: it is not a regular file of 1 byte to %d MiB", ErrInvalidSupplied, limit>>20)
	}
	staged, _, digest, err := writeTemp(dir, stagePattern, contextReader{ctx: ctx, reader: readSupplied(file)}, limit)
	switch {
	case ctx.Err() != nil && err != nil:
		return "", "", ctx.Err()
	case errors.Is(err, errTooLarge):
		return "", "", fmt.Errorf("%w: it grew while it was copied", ErrInvalidSupplied)
	case err != nil:
		return "", "", fmt.Errorf("staging the supplied file in %s: %w", dir, err)
	}
	return staged, digest, nil
}

// removeStaleCopies empties update/supplied once at start, before any request can run (Run sets current after it): a
// copy there is left only by a reader a crash or restart cut short. Best effort; a failure is logged once.
func (u *Updater) removeStaleCopies() {
	dir := updatePath(suppliedName)
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return
	}
	err := checkStateChain(dir)
	if err == nil {
		var entries []os.DirEntry
		entries, err = os.ReadDir(dir)
		for _, entry := range entries {
			err = errors.Join(err, os.Remove(filepath.Join(dir, entry.Name())))
		}
	}
	if err != nil {
		u.deps.Log.Warn("leftover copies of supplied update files were not removed", "error", err)
	}
}
