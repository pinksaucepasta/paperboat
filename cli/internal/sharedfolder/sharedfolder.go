// Package sharedfolder reads a folder for somebody who is not at this computer: the files and folders inside it, never
// outside it and never through a link.
package sharedfolder

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
)

// ErrTooMany means a folder holds more, or deeper, than one Walk covers.
var ErrTooMany = errors.New("the folder holds too many files and folders")

// Enter opens the folder name, one entry of parent. A link is refused, also one put in the folder's place between the
// check and the open, and nothing opened from the answer can lie outside it.
func Enter(parent *os.Root, name string) (*os.Root, error) {
	before, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if before.Mode().Type() != fs.ModeDir {
		return nil, fs.ErrNotExist
	}
	folder, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := folder.Stat(".")
	if err != nil || !os.SameFile(before, opened) {
		folder.Close()
		return nil, errors.Join(fs.ErrNotExist, err)
	}
	return folder, nil
}

// OpenEntry opens the plain file or folder name, one entry of parent, refusing links as Enter does.
func OpenEntry(parent *os.Root, name string) (*os.File, fs.FileInfo, error) {
	before, err := parent.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !plain(before) {
		return nil, nil, fs.ErrNotExist
	}
	file, err := parent.Open(name)
	if err != nil {
		return nil, nil, err
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) {
		file.Close()
		return nil, nil, errors.Join(fs.ErrNotExist, err)
	}
	return file, opened, nil
}

// Open opens the file or folder at name, a slash-separated path inside folder ("." is the folder itself). Everything that
// is not shared (a link, a special file, what no path can name) answers fs.ErrNotExist. The caller closes the file.
func Open(folder *os.Root, name string) (*os.File, fs.FileInfo, error) {
	// Localize refuses what Windows reads as something else than a name: a drive, a stream, a device, a backslash.
	if _, err := filepath.Localize(name); err != nil || len(name) > transfername.MaxFolderPathBytes {
		return nil, nil, fs.ErrNotExist
	}
	parent := folder
	defer func() {
		if parent != folder {
			parent.Close()
		}
	}()
	for {
		first, rest, nested := strings.Cut(name, "/")
		if first != "." {
			info, err := parent.Lstat(first)
			if err != nil {
				return nil, nil, err
			}
			if !Visible(info) {
				return nil, nil, fs.ErrNotExist
			}
		}
		if !nested {
			return OpenEntry(parent, first)
		}
		next, err := Enter(parent, first)
		if err != nil {
			return nil, nil, err
		}
		if parent != folder {
			parent.Close()
		}
		parent, name = next, rest
	}
}

// List reads at most limit entries of an open folder and gives those that are shared, in no order.
func List(folder *os.File, limit int) ([]fs.FileInfo, error) {
	infos, _, err := ListShared(folder, limit)
	return infos, err
}

// ListShared is List and says whether an entry it read is a link, which is never listed.
func ListShared(folder *os.File, limit int) (infos []fs.FileInfo, leftOut bool, err error) {
	entries, err := folder.ReadDir(limit)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, err
	}
	infos = make([]fs.FileInfo, 0, len(entries))
	for _, entry := range entries {
		if isLink(entry.Type()) {
			leftOut = true
		} else if info, err := entry.Info(); err == nil && Visible(info) {
			infos = append(infos, info)
		}
	}
	return infos, leftOut, nil
}

// Walk visits everything shared in folder, a folder before what is in it, by its slash-separated path and in
// order of name. It ends with ErrTooMany rather than leave something out.
func Walk(folder *os.Root, visit func(name string, info fs.FileInfo) error) error {
	left := transfername.MaxFolderEntries
	var walk func(name string) error
	walk = func(name string) error {
		file, info, err := Open(folder, name)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			file.Close()
			return fs.ErrNotExist // replaced since it was listed
		}
		entries, err := file.ReadDir(left + 1)
		file.Close()
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if left -= len(entries); left < 0 {
			return ErrTooMany
		}
		slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
		for _, entry := range entries {
			info, err := entry.Info()
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if !Visible(info) {
				continue
			}
			child := path.Join(name, entry.Name())
			if len(child) > transfername.MaxFolderPathBytes {
				return ErrTooMany
			}
			if err := visit(child, info); err != nil {
				return err
			}
			if info.IsDir() {
				if err := walk(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(".")
}

// plain: a file or a folder. A Windows junction is a folder with ModeIrregular, so it is neither.
func plain(info fs.FileInfo) bool {
	return info.Mode().Type() == fs.ModeDir || info.Mode().IsRegular()
}

// isLink: a symlink, or a Windows junction or other reparse point.
func isLink(mode fs.FileMode) bool {
	return mode&fs.ModeSymlink != 0 || runtime.GOOS == "windows" && mode&fs.ModeIrregular != 0
}

// Visible reports whether an entry of a shared folder is shared: a plain file or folder that can be named in a path.
// info comes from Lstat or a directory listing, so a link shows itself and not what it leads to.
func Visible(info fs.FileInfo) bool {
	name := info.Name()
	return plain(info) && utf8.ValidString(name) && !strings.ContainsRune(name, '\\')
}
