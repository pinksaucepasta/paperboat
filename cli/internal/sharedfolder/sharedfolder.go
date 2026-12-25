// Package sharedfolder opens what a person shares when they share a folder: files and folders inside it, never outside
// it, never hidden ones and never through a link.
package sharedfolder

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
)

// Open opens the file or folder at name, a slash-separated path inside folder ("." is the folder itself). Everything that
// is not shared answers fs.ErrNotExist, so an answer never tells that a hidden file is there. The caller closes the file.
func Open(folder, name string) (*os.File, os.FileInfo, error) {
	if !fs.ValidPath(name) {
		return nil, nil, fs.ErrNotExist
	}
	local, err := filepath.Localize(name)
	if err != nil {
		return nil, nil, fs.ErrNotExist
	}
	// The root keeps every step inside the folder, also when somebody swaps a part of the path for a link meanwhile.
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	for part := name; part != "."; part = path.Dir(part) {
		info, err := root.Lstat(filepath.FromSlash(part))
		if err != nil {
			return nil, nil, err
		}
		if !Visible(info) {
			return nil, nil, fs.ErrNotExist
		}
	}
	file, err := root.Open(local)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, info, nil
}

// Visible reports whether an entry of a shared folder is shared: a plain file or folder that is not hidden. info comes from
// Lstat or a directory listing, so a link shows itself and not what it leads to.
func Visible(info fs.FileInfo) bool {
	return (info.IsDir() || info.Mode().IsRegular()) && !hiddenName(info.Name()) && !hiddenAttribute(info)
}

func hiddenName(name string) bool {
	// HFS+ ignores invisible characters in names: an invisible one before ".git" still opens .git.
	name = strings.TrimLeftFunc(name, func(r rune) bool { return unicode.Is(unicode.Cf, r) })
	// Windows opens .git as GIT~1 too.
	return strings.HasPrefix(name, ".") || runtime.GOOS == "windows" && strings.Contains(name, "~")
}
