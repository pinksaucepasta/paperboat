// Package folderunpack checks and unpacks the tar a sent folder travels as (internal/filetransfer/folder.go writes it),
// the same for every receiver. Only folders and regular files are stored, every name is held to the rules of a single
// received file, no entry comes before its folder and none twice; files are 0600 and folders 0700 (the sender's modes are
// ignored, so nothing arrives executable or setuid). The tar comes from another machine: nothing in it is trusted.
package folderunpack

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
)

// Refusal is a folder this receiver does not store.
type Refusal struct{ Path, Reason string }

func (r *Refusal) Error() string { return r.Path + ": " + r.Reason }

// EntryLimit is replaced by tests to avoid making a hundred thousand files.
var EntryLimit = transfername.MaxFolderEntries

// Create makes one unpacked file. Tests replace it to stand in for a disk that fills up part way through a folder.
var Create = func(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

// walk checks every entry of a folder tar and hands each folder and regular file to visit.
func walk(content io.Reader, platform string, visit func(rel string, dir bool, size int64, data io.Reader) error) error {
	archive := tar.NewReader(content)
	seen := map[string]bool{} // path (lower-cased where the receiver ignores case) -> is a folder
	key := func(rel string) string {
		if platform == "windows" || platform == "darwin" {
			return strings.ToLower(rel)
		}
		return rel
	}
	for count := 1; ; count++ {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err // the caller stopped; the archive is not at fault
		}
		if err != nil {
			return &Refusal{"the folder", "its archive is damaged: " + err.Error()}
		}
		rel := strings.TrimSuffix(header.Name, "/")
		dir := header.Typeflag == tar.TypeDir
		switch {
		case !dir && header.Typeflag != tar.TypeReg:
			return &Refusal{rel, "only folders and regular files are stored, not links or special files"}
		case sparse(header):
			// A sparse entry unpacks to far more than the archive holds, past every size limit.
			return &Refusal{rel, "sparse files are not stored"}
		case count > EntryLimit:
			return &Refusal{rel, fmt.Sprintf("the folder holds more than %d files and folders", EntryLimit)}
		case header.Size < 0 || dir && header.Size != 0:
			return &Refusal{rel, "invalid size"}
		}
		if reason := transfername.FolderPathRefusal(platform, rel); reason != "" {
			return &Refusal{rel, reason}
		}
		if seen[key(rel)] || seen[key(rel)+"/"] {
			return &Refusal{rel, "the name appears twice (names are not case-sensitive on this machine)"}
		}
		if i := strings.LastIndexByte(rel, '/'); i >= 0 && !seen[key(rel[:i])+"/"] {
			return &Refusal{rel, "it comes before its folder"}
		}
		if dir {
			seen[key(rel)+"/"] = true
		} else {
			seen[key(rel)] = true
		}
		if err := visit(rel, dir, header.Size, archive); err != nil {
			return err
		}
	}
}

func sparse(header *tar.Header) bool {
	for name := range header.PAXRecords {
		if strings.HasPrefix(name, "GNU.sparse.") {
			return true
		}
	}
	return false
}

// Check refuses a folder that a receiver on platform ("windows", "darwin"; anything else names files as Linux does)
// cannot store. A refusal is a *Refusal.
func Check(content io.Reader, platform string) error {
	return walk(content, platform, func(string, bool, int64, io.Reader) error { return nil })
}

// Unpack writes the folder tar into the new folder dest. The caller removes dest on failure.
func Unpack(content io.Reader, platform, dest string) error {
	if err := os.Mkdir(dest, 0o700); err != nil {
		return err
	}
	return walk(content, platform, func(rel string, dir bool, size int64, data io.Reader) error {
		path := filepath.Join(dest, filepath.FromSlash(rel))
		if dir {
			return os.Mkdir(path, 0o700)
		}
		out, err := Create(path)
		if err != nil {
			return err
		}
		_, copyErr := io.CopyN(out, data, size)
		return errors.Join(copyErr, out.Close())
	})
}

var errDiffers = errors.New("the folder differs from the archive")

// Holds reports that the folder dir has everything the folder tar holds, byte for byte: it is what was unpacked from it,
// or loses nothing when taken for it. Links are never followed.
func Holds(content io.Reader, platform, dir string) (bool, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.IsDir() {
		return false, err
	}
	err = walk(content, platform, func(rel string, isDir bool, size int64, data io.Reader) error {
		path := filepath.Join(dir, filepath.FromSlash(rel))
		info, err := os.Lstat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return errDiffers
		case err != nil:
			return err
		case isDir && info.IsDir():
			return nil
		case isDir || !info.Mode().IsRegular() || info.Size() != size:
			return errDiffers
		}
		return sameBytes(path, data)
	})
	if errors.Is(err, errDiffers) {
		return false, nil
	}
	return err == nil, err
}

func sameBytes(path string, want io.Reader) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	expected, found := make([]byte, 32<<10), make([]byte, 32<<10)
	for {
		n, err := io.ReadFull(want, expected)
		if n > 0 {
			if _, readErr := io.ReadFull(file, found[:n]); errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
				return errDiffers
			} else if readErr != nil {
				return readErr
			}
			if !bytes.Equal(expected[:n], found[:n]) {
				return errDiffers
			}
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

var renameMu sync.Mutex

// RenameNoReplace renames from to to and never replaces what appeared there meanwhile; ErrExist then means what it
// means for os.Link.
func RenameNoReplace(from, to string) error {
	renameMu.Lock()
	defer renameMu.Unlock()
	if _, err := os.Lstat(to); err == nil {
		return fs.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	//paperboat:allow-source-policy atomic-replacement owner=folder-unpack reason=rename-without-replacing
	return os.Rename(from, to)
}
