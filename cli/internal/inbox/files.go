package inbox

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/cli/internal/sharedfolder"
)

const (
	// ScanLimit bounds the directory entries read, so a huge folder cannot stall a caller.
	ScanLimit = 5000
	// CountLimit is the most entries of a received folder that are counted: a folder that holds more says so many.
	CountLimit = 1000
	// FileIDLength is the length of a file id (hex of the first 8 bytes of the name's SHA-256).
	FileIDLength = 16
)

// ErrFileNotFound means no delivered file or folder has this id, or nothing is at this path in it.
var ErrFileNotFound = errors.New("inbox file not found")

// File is one delivered file or folder in the Inbox folder, or one entry inside such a folder.
type File struct {
	ID         string
	Name       string
	Path       string // slash-separated, inside the Inbox folder; Name for a delivered one
	Size       int64  // 0 for a folder
	ReceivedAt time.Time
	Folder     bool
	Items      int // what a folder holds, at most CountLimit; only in Entries and ListFolder
}

// FileID is stable for a path inside the Inbox folder, slash-separated (a delivered file's is its name), so a listing
// and a later read or delete agree on the file.
func FileID(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:8])
}

// ValidFileID reports whether id has the shape FileID produces.
func ValidFileID(id string) bool {
	if len(id) != FileIDLength {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil && id == strings.ToLower(id)
}

// deliveredName reports whether name can be a file or folder of the user in the Inbox folder: any name but those of the
// files Paperboat keeps there itself.
func deliveredName(name string) bool {
	return name != "" && name != "." && name != ".." && !OwnedFileName(name) && len(name) <= 255 && utf8.ValidString(name) && !strings.ContainsAny(name, "/\\\x00")
}

// delivered lists the files and folders delivered to the Inbox folder, newest first; at most ScanLimit entries are read.
// Paperboat's own files (the receipt journal, partial downloads), links and special files are not Inbox files.
func delivered(inbox *os.Root) ([]File, error) {
	handle, err := inbox.Open(".")
	if err != nil {
		return nil, err
	}
	defer handle.Close()
	entries, err := handle.ReadDir(ScanLimit)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	files := make([]File, 0, len(entries))
	for _, entry := range entries {
		if !deliveredName(entry.Name()) || entry.Type() != fs.ModeDir && !entry.Type().IsRegular() {
			continue
		}
		if info, err := entry.Info(); err == nil {
			files = append(files, fileOf(info))
		}
	}
	slices.SortFunc(files, newestFirst)
	return files, nil
}

func newestFirst(a, b File) int {
	return cmp.Or(b.ReceivedAt.Compare(a.ReceivedAt), strings.Compare(a.Name, b.Name), strings.Compare(a.Path, b.Path))
}

func fileOf(info fs.FileInfo) File {
	file := File{ID: FileID(info.Name()), Name: info.Name(), Path: info.Name(), Size: info.Size(), ReceivedAt: info.ModTime().UTC(), Folder: info.IsDir()}
	if file.Folder {
		file.Size = 0
	}
	return file
}

// Entries lists the delivered files and folders, newest first, at most limit of them, and how many there are.
func Entries(root string, limit int) ([]File, int, error) {
	inbox, err := os.OpenRoot(root)
	if err != nil {
		return nil, 0, err
	}
	defer inbox.Close()
	files, err := delivered(inbox)
	if err != nil {
		return nil, 0, err
	}
	total := len(files)
	files = files[:min(total, limit)]
	for i, file := range files {
		if file.Folder {
			files[i].Items = countItems(inbox, file.Name)
		}
	}
	return files, total, nil
}

// Those lists the files and folders that have one of these ids, newest first; the others are gone.
func Those(root string, ids []string) ([]File, error) {
	inbox, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer inbox.Close()
	top, err := delivered(inbox)
	if err != nil {
		return nil, err
	}
	files := slices.DeleteFunc(slices.Clone(top), func(file File) bool { return !slices.Contains(ids, file.ID) })
	for _, id := range slices.Compact(slices.Sorted(slices.Values(ids))) {
		if slices.ContainsFunc(top, func(file File) bool { return file.ID == id }) {
			continue
		}
		// reach fails only for what is not there.
		if parent, file, err := reach(inbox, id, recall(root, id)); err == nil {
			parent.Close()
			files = append(files, file)
		}
	}
	slices.SortFunc(files, newestFirst)
	return files, nil
}

// countItems counts what is shared in the folder name, one entry of parent.
func countItems(parent *os.Root, name string) int {
	folder, _, err := sharedfolder.OpenEntry(parent, name)
	if err != nil {
		return 0
	}
	defer folder.Close()
	infos, _ := sharedfolder.List(folder, CountLimit)
	return len(infos)
}

// Find resolves an id to a file or folder by looking at the Inbox folder, never at a path the caller supplied: a
// delivered one, or one inside a delivered folder that was listed by ListFolder or kept by Pin.
func Find(root, id string) (File, error) {
	parent, file, err := find(root, id)
	if err != nil {
		return File{}, err
	}
	return file, parent.Close()
}

// find is Find with the folder that holds the item left open: the item is file.Name in it, and is entered, opened and
// removed there, so a link swapped in anywhere is refused. The caller closes it.
func find(root, id string) (*os.Root, File, error) {
	if !ValidFileID(id) {
		return nil, File{}, ErrFileNotFound
	}
	inbox, err := os.OpenRoot(root)
	if err != nil {
		return nil, File{}, err
	}
	files, err := delivered(inbox)
	if i := slices.IndexFunc(files, func(file File) bool { return file.ID == id }); i >= 0 {
		return inbox, files[i], nil
	}
	var parent *os.Root
	var file File
	if err == nil {
		parent, file, err = reach(inbox, id, recall(root, id))
	}
	if closeErr := inbox.Close(); err == nil && closeErr != nil {
		parent.Close()
		err = closeErr
	}
	if err != nil {
		return nil, File{}, err
	}
	return parent, file, nil
}

// OpenFolder opens a folder; a link put in its place is refused. The caller closes it.
func OpenFolder(root, id string) (*os.Root, File, error) {
	parent, file, err := find(root, id)
	if err != nil {
		return nil, File{}, err
	}
	defer parent.Close()
	if !file.Folder {
		return nil, File{}, ErrFileNotFound
	}
	folder, err := sharedfolder.Enter(parent, file.Name)
	if err != nil {
		return nil, File{}, ErrFileNotFound
	}
	return folder, file, nil
}

// Open opens a file for reading; a folder is not one, and a link put in the file's place is refused.
func Open(root, id string) (*os.File, File, error) {
	parent, file, err := find(root, id)
	if err != nil {
		return nil, File{}, err
	}
	defer parent.Close()
	if file.Folder {
		return nil, File{}, ErrFileNotFound
	}
	handle, now, err := opened(sharedfolder.OpenEntry(parent, file.Name))
	if err != nil {
		return nil, File{}, err
	}
	now.ID, now.Path = file.ID, file.Path
	return handle, now, nil
}

// OpenInFolder opens the file at path, slash-separated, inside an open delivered folder (sharedfolder says what is there).
func OpenInFolder(folder *os.Root, path string) (*os.File, File, error) {
	return opened(sharedfolder.Open(folder, path))
}

func opened(handle *os.File, info fs.FileInfo, err error) (*os.File, File, error) {
	if err != nil {
		return nil, File{}, ErrFileNotFound
	}
	if info.IsDir() {
		handle.Close()
		return nil, File{}, ErrFileNotFound
	}
	return handle, fileOf(info), nil
}

// FolderEntries lists one level of an open delivered folder: the folder at path inside it, "" for the folder itself.
// Folders come first, then by name; at most limit entries, and how many there are (at most ScanLimit are read).
func FolderEntries(folder *os.Root, path string, limit int) ([]File, int, error) {
	files, _, err := level(folder, cmp.Or(path, "."))
	if err != nil {
		return nil, 0, err
	}
	return files[:min(len(files), limit)], len(files), nil
}

// level reads the folder at name inside folder: what is shared in it, folders first, then by name. leftOut: it also
// holds a link, which is never listed.
func level(folder *os.Root, name string) (files []File, leftOut bool, err error) {
	handle, info, err := sharedfolder.Open(folder, name)
	if err != nil {
		return nil, false, ErrFileNotFound
	}
	defer handle.Close()
	if !info.IsDir() {
		return nil, false, ErrFileNotFound
	}
	infos, leftOut, err := sharedfolder.ListShared(handle, ScanLimit)
	if err != nil {
		return nil, false, err
	}
	files = make([]File, 0, len(infos))
	for _, info := range infos {
		files = append(files, fileOf(info))
	}
	slices.SortFunc(files, func(a, b File) int {
		if a.Folder != b.Folder {
			if a.Folder {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return files, leftOut, nil
}

// Size is a file's size, or that of all the files in a folder.
func Size(root, id string) (int64, error) {
	parent, file, err := find(root, id)
	if err != nil {
		return 0, err
	}
	defer parent.Close()
	if !file.Folder {
		return file.Size, nil
	}
	folder, err := sharedfolder.Enter(parent, file.Name)
	if err != nil {
		return 0, ErrFileNotFound
	}
	defer folder.Close()
	var size int64
	err = sharedfolder.Walk(folder, func(_ string, info fs.FileInfo) error {
		if !info.IsDir() {
			size += info.Size()
		}
		return nil
	})
	return size, err
}

// Remove deletes one file, or a folder with everything in it; the receipt journal is left as it is.
// Links inside the folder are deleted, never what they point to.
func Remove(root, id string) error {
	parent, file, err := find(root, id)
	if err != nil {
		return err
	}
	defer parent.Close()
	info, err := parent.Lstat(file.Name)
	if err != nil || file.Folder && info.Mode().Type() != fs.ModeDir || !file.Folder && !info.Mode().IsRegular() {
		return ErrFileNotFound
	}
	if file.Folder {
		err = parent.RemoveAll(file.Name)
	} else if err = parent.Remove(file.Name); errors.Is(err, os.ErrNotExist) {
		return ErrFileNotFound
	}
	if err == nil {
		forget(root, file.Path)
	}
	return err
}
