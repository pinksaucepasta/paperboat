package inbox

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Settle applies the uninstall rule for the Paperboat Inbox (~/Paperboat/Inbox) on every platform: an Inbox
// that holds no user files (empty folders, OS clutter and the Inbox's own markers; see inboxClutter) is removed, and its ~/Paperboat parent with it when
// that is left empty; an Inbox that holds any file is kept, and returned so uninstall can say so with its path. A
// path that cannot be read is kept (never delete what could not be inspected).
func Settle(inboxes []string) (kept []string) {
	for _, path := range inboxes {
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			kept = append(kept, path)
			continue
		}
		holdsFiles, err := directoryHoldsFiles(path)
		if err != nil || holdsFiles {
			kept = append(kept, path)
			continue
		}
		if err := removeEmptyTree(path); err != nil {
			kept = append(kept, path)
			continue
		}
		// The emptied ~/Paperboat goes too; os.Remove refuses one that is not empty, Lstat skips a link.
		if parent, err := os.Lstat(filepath.Dir(path)); err == nil && parent.IsDir() {
			_ = os.Remove(filepath.Dir(path))
		}
	}
	return kept
}

// inboxClutter reports a file that is not a user file: OS clutter (.DS_Store, ._* AppleDouble, .localized, Icon\r,
// desktop.ini, Thumbs.db) or a file the Inbox keeps itself (inbox.OwnedFileName, including atomicfile temporaries). Coordinator decision
// 2026-12-01; everything else, other dotfiles and symlinks included, is a user file.
func inboxClutter(entry fs.DirEntry) bool {
	if !entry.Type().IsRegular() {
		return false // a symlink, socket or device is the user's (and is never followed)
	}
	name := entry.Name()
	switch {
	case name == ".DS_Store", name == ".localized", name == "Icon\r", strings.HasPrefix(name, "._"):
		return true
	case strings.EqualFold(name, "desktop.ini"), strings.EqualFold(name, "Thumbs.db"):
		return true
	}
	return OwnedFileName(name)
}

// directoryHoldsFiles reports whether a user file is under root. Symlinks are not followed.
func directoryHoldsFiles(root string) (bool, error) {
	found := false
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() && !inboxClutter(entry) {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found, err
}

// removeEmptyTree removes root's clutter files, then its directories deepest first with os.Remove, which refuses any
// directory that is not empty, so a file that appeared since the check is never deleted.
func removeEmptyTree(root string) error {
	var directories []string
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			directories = append(directories, path)
			return nil
		}
		if !inboxClutter(entry) {
			return errors.New("the Inbox holds a user file")
		}
		return os.Remove(path)
	}); err != nil {
		return err
	}
	for index := len(directories) - 1; index >= 0; index-- {
		if err := os.Remove(directories[index]); err != nil {
			return err
		}
	}
	return nil
}
