//go:build !windows

// Package atomicfile replaces a file so that readers see the old or the new content, with the intended permissions
// from the first byte.
package atomicfile

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/google/renameio/v2"
)

type Stage string

const (
	StageValidate Stage = "validate"
	StageCreate   Stage = "create"
	StageWrite    Stage = "write"
	StageOwner    Stage = "owner"
	StageReplace  Stage = "replace"
	StageSyncDir  Stage = "sync_parent"
)

type Error struct {
	Stage Stage
	Path  string
	Err   error
}

func (e *Error) Error() string { return "atomic file write failed" }
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

type Options struct {
	Mode     fs.FileMode
	OwnerUID int
	OwnerGID int
	// Volatile skips the disk flushes, over a second each on a slow disk, for a file its writer makes again after a power cut
	// (a cache, what a running process tells the others). Its reader must treat a damaged file as a missing one. Replacing
	// stays atomic for other processes and across a crash of this one.
	Volatile bool
}

func Write(path string, data []byte, options Options) error {
	return WriteFrom(path, bytes.NewReader(data), options)
}

// WriteFrom is Write with the content streamed from r, so a large file (a pb binary) is never held in memory. An
// error from r leaves path as it was.
func WriteFrom(path string, r io.Reader, options Options) (resultErr error) {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) || options.Mode.Perm() == 0 || options.Mode&^fs.ModePerm != 0 || options.OwnerUID < -1 || options.OwnerGID < -1 {
		return &Error{Stage: StageValidate, Path: path, Err: errors.New("invalid path, mode, or owner")}
	}
	parent := filepath.Dir(path)
	parentInfo, err := os.Lstat(parent)
	if err != nil || !parentInfo.IsDir() || parentInfo.Mode()&os.ModeSymlink != 0 {
		if err == nil {
			err = errors.New("parent is not a real directory")
		}
		return &Error{Stage: StageValidate, Path: path, Err: err}
	}
	if info, statErr := os.Lstat(path); statErr == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return &Error{Stage: StageValidate, Path: path, Err: errors.New("destination is not a regular file")}
		}
		if options.OwnerUID >= 0 && fileOwnerUID(info) != options.OwnerUID {
			return &Error{Stage: StageValidate, Path: path, Err: errors.New("destination owner mismatch")}
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return &Error{Stage: StageValidate, Path: path, Err: statErr}
	}

	pending, err := renameio.NewPendingFile(path,
		renameio.WithTempDir(parent),
		renameio.WithStaticPermissions(options.Mode.Perm()),
	)
	if err != nil {
		return &Error{Stage: StageCreate, Path: path, Err: err}
	}
	published := false
	defer func() {
		if published {
			return
		}
		if err := pending.Cleanup(); err != nil {
			resultErr = errors.Join(resultErr, &Error{Stage: StageWrite, Path: path, Err: err})
		}
	}()
	if _, err := io.Copy(pending, r); err != nil {
		return &Error{Stage: StageWrite, Path: path, Err: err}
	}
	if options.OwnerUID >= 0 || options.OwnerGID >= 0 {
		if err := pending.Chown(options.OwnerUID, options.OwnerGID); err != nil {
			return &Error{Stage: StageOwner, Path: path, Err: err}
		}
	}
	if options.Volatile {
		// A full quota or a network disk may report a failed write only here: a cut-off file must not replace the good one.
		if err := pending.Close(); err != nil {
			return &Error{Stage: StageWrite, Path: path, Err: err}
		}
		//paperboat:allow-source-policy atomic-replacement owner=atomicfile reason=same-directory-unflushed-volatile-replacement
		if err := os.Rename(pending.Name(), path); err != nil {
			return &Error{Stage: StageReplace, Path: path, Err: err}
		}
		published = true
		return nil
	}
	if err := pending.CloseAtomicallyReplace(); err != nil {
		return &Error{Stage: StageReplace, Path: path, Err: err}
	}
	if err := syncDirectory(parent); err != nil {
		return &Error{Stage: StageSyncDir, Path: path, Err: err}
	}
	return nil
}

// Flush puts a file written with Volatile on the disk as it is now. A file that is gone needs none.
func Flush(path string) error {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close(), syncDirectory(filepath.Dir(path)))
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}
