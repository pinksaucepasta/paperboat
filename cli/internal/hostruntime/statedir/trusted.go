package statedir

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

// readTrusted reads a root-owned file under root/ with a size limit. openTrusted (per platform) opens it without
// following a symlink and checks the opened file itself (regular, owner root/SYSTEM/Administrators, not writable
// by others), so the file checked is the file read.
func readTrusted(path string, limit int64) ([]byte, error) {
	file, err := openTrusted(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return data, nil
}

// CustodyError is a trusted read refused for what is at Path, not for what it holds: the folder that holds the file
// (Folder) or the file itself is of the wrong type, has another owner, or is writable by group or others. Callers
// branch on it with errors.As (the remedy differs: a folder is fixed in place, a stray file or directory removed).
type CustodyError struct {
	Path         string
	Folder       bool        // Path is the folder the file must be in
	Type         fs.FileMode // what is at Path: fs.ModeDir, fs.ModeSymlink, fs.ModeIrregular, or 0 for a regular file
	WrongOwner   bool
	OpenToOthers bool
}

func (e *CustodyError) Error() string {
	switch {
	case e.Folder:
		return e.Path + " is not a directory owned by root and closed to others"
	case e.Type == fs.ModeSymlink:
		return e.Path + " is a symbolic link"
	case e.Type != 0:
		return e.Path + " is not a regular file"
	}
	return e.Path + " is not owned by root or is writable by others"
}

// writeTrusted replaces path atomically with mode 0600 in a directory it creates as 0700. The owner and access
// are per platform (rootFileOptions): Unix root:root, or the process's own account in user mode; Windows the
// root\ DACL (SYSTEM + Administrators, protected), never a POSIX owner.
func writeTrusted(path string, data []byte) error {
	if err := insideRoot(path); err != nil { // never a root-owned file in user/ (B8)
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(path, data, rootFileOptions())
}

// ReadRootFile reads a file under RootDir() with readTrusted's checks (no link, regular file, owner root/SYSTEM/
// Administrators, not writable by others) and a size limit. paperboatd's own packages (rootupdate, recipeenv)
// keep their root/ records with it and WriteRootFile.
func ReadRootFile(path string, limit int64) ([]byte, error) {
	if err := insideRoot(path); err != nil {
		return nil, err
	}
	return readTrusted(path, limit)
}

// WriteRootFile replaces a file under RootDir() atomically (writeTrusted).
func WriteRootFile(path string, data []byte) error { return writeTrusted(path, data) }

func insideRoot(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("%q is not an absolute path", path)
	}
	rel, err := filepath.Rel(RootDir(), filepath.Clean(path))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("%s is not inside %s", path, RootDir())
	}
	return nil
}
