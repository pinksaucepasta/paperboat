// Package maninstall installs and removes the man pages a program carries inside its executable: pb's and pbh's.
package maninstall

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const manualMarker = ".\\\" Paperboat managed manual v1\n"

// Set is one program's pages: man/man1/*.1 in Pages, named Program.1 and Program-*.1.
type Set struct {
	Program string
	Pages   fs.FS
}

// Install writes the manuals from this binary to a man root (not its man1
// subdirectory). Each page is replaced atomically. A failed invocation can be
// retried; unrelated pages and directories are never removed.
func (s Set) Install(directory string) error {
	directory, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	section := filepath.Join(directory, "man1")
	if err := os.MkdirAll(section, 0755); err != nil {
		return err
	}
	if err := realDirectory(section); err != nil {
		return err
	}
	entries, err := fs.ReadDir(s.Pages, "man/man1")
	if err != nil {
		return err
	}
	current, wrote := make(map[string]bool, len(entries)), false
	for _, entry := range entries {
		data, err := fs.ReadFile(s.Pages, "man/man1/"+entry.Name())
		if err != nil {
			return err
		}
		page, path := append([]byte(manualMarker), data...), filepath.Join(section, entry.Name())
		if unchanged(path, page) {
			current[entry.Name()] = true // two fsyncs per page are too slow for the updater's deadline on a small VM
			continue
		}
		if err := writePage(path, page); err != nil {
			return fmt.Errorf("install manual %s: %w", entry.Name(), err)
		}
		current[entry.Name()], wrote = true, true
	}
	// One directory sync makes every rename durable. The pages are regenerable, and a page the crash left empty
	// differs in size, so the next refresh rewrites it (one sync at the end covers every page).
	if wrote {
		if err := syncDirectory(section); err != nil {
			return err
		}
	}
	return s.removeOwned(section, current)
}

// syncFile is the only fsync of a refresh; tests count it.
// Windows cannot flush a directory handle (FlushFileBuffers needs a file opened for writing) and NTFS journals
// the rename, so a directory is not synced there.
var syncFile = func(file *os.File) error {
	if info, err := file.Stat(); runtime.GOOS == "windows" && err == nil && info.IsDir() {
		return nil
	}
	return file.Sync()
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(syncFile(directory), directory.Close())
}

// writePage replaces path with page through a temporary file in the same directory and a rename: readers see the old or
// the new page. Like atomicfile it refuses a destination that is not a regular file; unlike it, it does not sync,
// because syncing every page outlasts the updater's deadline.
func writePage(path string, page []byte) (resultErr error) {
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return errors.New("destination is not a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	//paperboat:allow-source-policy atomic-replacement owner=manual reason=unfsynced-batch-page-refresh
	temporary, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(resultErr, os.Remove(temporary.Name()))
		}
	}()
	if _, err := temporary.Write(page); err != nil {
		return errors.Join(err, temporary.Close())
	}
	if err := temporary.Chmod(0644); err != nil {
		return errors.Join(err, temporary.Close())
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	//paperboat:allow-source-policy atomic-replacement owner=manual reason=unfsynced-batch-page-refresh
	return os.Rename(temporary.Name(), path)
}

// unchanged reports whether path is already a regular, world-readable file holding exactly page (Windows has no
// POSIX mode: it reports 0666, and access comes from the directory's ACL).
func unchanged(path string, page []byte) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm() != 0644) || info.Size() != int64(len(page)) {
		return false
	}
	existing, err := os.ReadFile(path)
	return err == nil && bytes.Equal(existing, page)
}

// Remove removes only the program's pages bearing our ownership marker, preserving shared
// man directories, symlinks and other programs' and third parties' documentation.
func (s Set) Remove(directory string) error {
	section := filepath.Join(directory, "man1")
	if _, err := os.Lstat(section); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := realDirectory(section); err != nil {
		return err
	}
	return s.removeOwned(section, nil)
}

func realDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("manual destination must be a real directory")
	}
	return nil
}

func (s Set) removeOwned(section string, keep map[string]bool) error {
	entries, err := os.ReadDir(section)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if keep[name] || (name != s.Program+".1" && (!strings.HasPrefix(name, s.Program+"-") || !strings.HasSuffix(name, ".1"))) || !entry.Type().IsRegular() {
			continue
		}
		path := filepath.Join(section, name)
		// The section may be writable by others: what is opened is checked on the handle, and opening never
		// blocks (a FIFO swapped in) or follows a link.
		file, err := os.OpenFile(path, os.O_RDONLY|manualOpenFlags, 0)
		if err != nil {
			// Gone, or swapped for a link or special file since the listing: not a page to remove. Anything
			// else (a page that cannot be read) is reported.
			if info, statErr := os.Lstat(path); statErr != nil && errors.Is(statErr, os.ErrNotExist) || statErr == nil && !info.Mode().IsRegular() {
				continue
			}
			return err
		}
		if info, statErr := file.Stat(); statErr != nil || !info.Mode().IsRegular() {
			_ = file.Close()
			if statErr != nil {
				return statErr
			}
			continue
		}
		prefix := make([]byte, len(manualMarker))
		_, readErr := io.ReadFull(file, prefix)
		closeErr := file.Close()
		if closeErr != nil || (readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF) {
			return errors.Join(readErr, closeErr)
		}
		if readErr != nil || !bytes.Equal(prefix, []byte(manualMarker)) {
			continue
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	return nil
}
