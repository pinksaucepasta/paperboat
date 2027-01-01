package ownedpaths

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
)

// Remove removes what Paperboat owns (ownedpaths) of one removal root, the root itself when nothing
// else is left in it, and never a preserved Inbox or anything behind a link.
func Remove(root string, preserved []string) error {
	root = filepath.Clean(root)
	if !filepath.IsAbs(root) || FilesystemRoot(root) {
		return errors.New("refusing unsafe Paperboat removal path")
	}
	if linkedDirectory(root) {
		for _, keep := range preserved {
			if Within(root, filepath.Clean(keep)) {
				return errors.New("refusing to traverse an unsafe Paperboat cleanup path containing the Inbox")
			}
		}
		return nil // the user linked the directory somewhere else; Foreign reports it
	}
	_, err := removeOwned(root, preserved, ForRoot(root))
	return err
}

func linkedDirectory(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	linked, err := IsLink(path, info)
	if err != nil || !linked {
		return false
	}
	target, err := os.Stat(path)
	return err == nil && target.IsDir()
}

// removeOwned removes the entry at path, which Paperboat owns; of a directory only the entries in owned (nil: all).
// kept reports that something was left on purpose.
func removeOwned(path string, preserved []string, owned Tree) (kept bool, result error) {
	containsInbox := false
	for _, keep := range preserved {
		keep = filepath.Clean(keep)
		if Within(keep, path) {
			// The Inbox or inside it. Preserve the complete Inbox tree, including user-created content unknown to us.
			return true, nil
		}
		containsInbox = containsInbox || Within(path, keep)
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	linked, err := IsLink(path, info)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if linked || !info.IsDir() || owned == nil && !containsInbox {
		if containsInbox {
			return false, errors.New("refusing to traverse an unsafe Paperboat cleanup path containing the Inbox")
		}
		return false, os.RemoveAll(path) // a link is removed as an entry
	}
	entries, err := os.ReadDir(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	kept = containsInbox
	for _, entry := range entries {
		child, ok := owned.Child(entry.Name())
		if !ok {
			kept = true
			continue
		}
		childKept, err := removeOwned(filepath.Join(path, entry.Name()), preserved, child)
		kept = kept || childKept
		result = errors.Join(result, err)
	}
	if kept || result != nil {
		return kept, result
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return false, nil
}

// Foreign lists what uninstall and reset leave in the removal roots because Paperboat did not create it.
func Foreign(roots, preserved []string) []string {
	found := map[string]bool{}
	var walk func(path string, owned Tree)
	walk = func(path string, owned Tree) {
		entries, err := os.ReadDir(path)
		if err != nil || owned == nil {
			return // gone, not a directory, or owned whole
		}
		for _, entry := range entries {
			path := filepath.Join(path, entry.Name())
			if insidePreserved(path, preserved) {
				continue
			}
			child, ok := owned.Child(entry.Name())
			if !ok {
				// A custom profile or state directory in here is a removal root of its own.
				if !slices.ContainsFunc(roots, func(root string) bool { return Within(path, root) }) {
					found[path] = true
				}
			} else if info, err := os.Lstat(path); err == nil && info.IsDir() {
				if linked, err := IsLink(path, info); err == nil && !linked {
					walk(path, child)
				}
			}
		}
	}
	for _, root := range roots {
		if linkedDirectory(root) {
			found[root] = true
		} else if !insidePreserved(root, preserved) {
			walk(root, ForRoot(root))
		}
	}
	// Two roots can be one directory in two spellings (macOS, Windows).
	result := make([]string, 0, len(found))
	for path := range found {
		result = append(result, path)
	}
	sort.Strings(result)
	unique := result[:0]
	for _, path := range result {
		if !slices.ContainsFunc(unique, func(seen string) bool { return Within(seen, path) && Within(path, seen) }) {
			unique = append(unique, path)
		}
	}
	return unique
}

func insidePreserved(path string, preserved []string) bool {
	return slices.ContainsFunc(preserved, func(keep string) bool { return Within(filepath.Clean(keep), path) })
}

// Within reports whether candidate is root or below it.
func Within(root, candidate string) bool {
	// macOS and Windows volumes are case-insensitive by default: the note lives under "paperboat" and the daemon's
	// state under "Paperboat", one directory, so a case-sensitive match removed the preserved diagnostics.
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		root, candidate = strings.ToLower(root), strings.ToLower(candidate)
	}
	relative, err := filepath.Rel(root, candidate)
	return err == nil && (relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator)))
}

// FilesystemRoot reports whether path is a whole volume.
func FilesystemRoot(path string) bool {
	path = filepath.Clean(path)
	return path == filepath.VolumeName(path)+string(os.PathSeparator)
}
