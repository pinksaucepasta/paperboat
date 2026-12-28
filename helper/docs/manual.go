// Package pbhdocs carries pbh's manual pages inside the pbh binary, the
// way cli/docs carries pb's: pbh install and pbh apply write them to the
// system man directory (as root), pbh uninstall removes what it owns, and
// pbh update refreshes them through the install it runs.
package pbhdocs

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

//go:embed man/man1/*.1
var manuals embed.FS

const manualMarker = ".\\\" Paperboat managed manual v1\n"

// Install writes the manuals from this binary to a man root (not its man1
// subdirectory), replacing each page atomically. Pages of another program
// in the same directory are never touched.
func Install(directory string) (resultErr error) {
	defer func() {
		if resultErr != nil {
			resultErr = fmt.Errorf("manual installation did not finish; some pages may already be installed: %w", resultErr)
		}
	}()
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
	entries, err := manuals.ReadDir("man/man1")
	if err != nil {
		return err
	}
	current := make(map[string]bool, len(entries))
	for _, entry := range entries {
		data, err := manuals.ReadFile("man/man1/" + entry.Name())
		if err != nil {
			return err
		}
		page, path := append([]byte(manualMarker), data...), filepath.Join(section, entry.Name())
		if unchanged(path, page) {
			current[entry.Name()] = true
			continue
		}
		if err := writePage(path, page); err != nil {
			return fmt.Errorf("install manual %s: %w", entry.Name(), err)
		}
		current[entry.Name()] = true
	}
	return removeOwned(section, current)
}

// Remove removes only pbh pages bearing our ownership marker, preserving
// pb's pages and third-party documentation in the same directory.
func Remove(directory string) (resultErr error) {
	defer func() {
		if resultErr != nil {
			resultErr = fmt.Errorf("owned manual removal did not finish: %w", resultErr)
		}
	}()
	section := filepath.Join(directory, "man1")
	if _, err := os.Lstat(section); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := realDirectory(section); err != nil {
		return err
	}
	return removeOwned(section, nil)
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

func removeOwned(section string, keep map[string]bool) error {
	entries, err := os.ReadDir(section)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if keep[name] || (name != "pbh.1" && (!strings.HasPrefix(name, "pbh-") || !strings.HasSuffix(name, ".1"))) || !entry.Type().IsRegular() {
			continue
		}
		path := filepath.Join(section, name)
		file, err := os.OpenFile(path, os.O_RDONLY, 0)
		if err != nil {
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

// writePage replaces path through a temporary file in the same directory
// and a rename: readers see the old or the new page.
func writePage(path string, page []byte) (resultErr error) {
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return errors.New("destination is not a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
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
	return os.Rename(temporary.Name(), path)
}

func unchanged(path string, page []byte) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0644 || info.Size() != int64(len(page)) {
		return false
	}
	existing, err := os.ReadFile(path)
	return err == nil && bytes.Equal(existing, page)
}
