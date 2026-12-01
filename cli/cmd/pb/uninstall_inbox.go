package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// settleInboxes applies the uninstall rule for the Paperboat Inbox (~/Paperboat/Inbox) on every platform: an Inbox
// that holds no user files (only Paperboat's own, empty, folders) is removed, and its ~/Paperboat parent with it when
// that is left empty; an Inbox that holds any file is kept, and returned so uninstall can say so with its path. A
// path that cannot be read is kept (never delete what could not be inspected).
func settleInboxes(inboxes []string) (kept []string) {
	for _, inbox := range inboxes {
		info, err := os.Lstat(inbox)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			kept = append(kept, inbox)
			continue
		}
		holdsFiles, err := directoryHoldsFiles(inbox)
		if err != nil || holdsFiles {
			kept = append(kept, inbox)
			continue
		}
		if err := removeEmptyTree(inbox); err != nil {
			kept = append(kept, inbox)
			continue
		}
		pruneEmptyParent(filepath.Dir(inbox))
	}
	return kept
}

// directoryHoldsFiles reports whether anything other than a directory (a file, a link, a socket) is under root.
func directoryHoldsFiles(root string) (bool, error) {
	found := false
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found, err
}

// removeEmptyTree removes root's directories deepest first with os.Remove, which refuses any directory that is not
// empty, so a file that appeared since the check is never deleted.
func removeEmptyTree(root string) error {
	var directories []string
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			directories = append(directories, path)
		}
		return nil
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
