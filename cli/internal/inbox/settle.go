package inbox

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Settle applies the uninstall rule for the Paperboat Inbox (DefaultPath) on every platform: an Inbox
// that holds no user files (empty folders, OS clutter and the Inbox's own markers; see inboxClutter) is removed, and a
// Mac's ~/Paperboat with it when that is left empty; an Inbox that holds any file is kept, and returned so uninstall can say so with its path. A
// path that cannot be read is kept (never delete what could not be inspected).
func Settle(inboxes []string) (kept []string) {
	for _, path := range inboxes {
		keep, gone := inspect(path)
		if gone {
			continue
		}
		if keep {
			kept = append(kept, path)
			continue
		}
		if err := removeEmptyTree(path); err != nil {
			kept = append(kept, path)
			continue
		}
		// The emptied ~/Paperboat goes too, never the user's Downloads or another parent; os.Remove refuses one that is
		// not empty, Lstat skips a link.
		dir := filepath.Dir(path)
		if parent, err := os.Lstat(dir); err == nil && parent.IsDir() && parent.Name() == "Paperboat" {
			_ = os.Remove(dir)
		}
	}
	return kept
}

// Kept returns the inboxes Settle would keep and deletes nothing: root's uninstall names the login user's Inbox that
// way, because that user's own process already settled it and root never deletes by path in a home directory.
func Kept(inboxes []string) (kept []string) {
	for _, path := range inboxes {
		if keep, _ := inspect(path); keep {
			kept = append(kept, path)
		}
	}
	return kept
}

// inspect says whether an Inbox must be kept (it holds a user file, or cannot be read) or is gone already.
func inspect(path string) (keep, gone bool) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, true
	}
	if err != nil || !info.IsDir() {
		return true, false
	}
	holdsFiles, err := directoryHoldsFiles(path)
	return err != nil || holdsFiles, false
}

// inboxClutter reports a file that is not a user file: OS clutter (.DS_Store, ._* AppleDouble, .localized, Icon\r,
// desktop.ini, Thumbs.db) or, in the top folder, a file the Inbox keeps itself (OwnedFileName). Coordinator decision
// 2026-12-01; everything else, other dotfiles and symlinks included, is a user file.
func inboxClutter(entry fs.DirEntry, top bool) bool {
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
	return top && OwnedFileName(name)
}

// unfinishedFolder reports a folder a killed delivery left in root: the Inbox's own, whatever it holds.
func unfinishedFolder(root, path string, entry fs.DirEntry) bool {
	return entry.IsDir() && atTop(root, path) && stagingFolderName(entry.Name())
}

func atTop(root, path string) bool { return filepath.Dir(path) == filepath.Clean(root) }

// directoryHoldsFiles reports whether a user file is under root. Symlinks are not followed.
func directoryHoldsFiles(root string) (bool, error) {
	found := false
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if unfinishedFolder(root, path, entry) {
			return filepath.SkipDir
		}
		if !entry.IsDir() && !inboxClutter(entry, atTop(root, path)) {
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
		if unfinishedFolder(root, path, entry) {
			if err := os.RemoveAll(path); err != nil {
				return err
			}
			return filepath.SkipDir
		}
		if entry.IsDir() {
			directories = append(directories, path)
			return nil
		}
		if !inboxClutter(entry, atTop(root, path)) {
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
