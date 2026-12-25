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
	Size       int64 // 0 for a folder
	ReceivedAt time.Time
	Folder     bool
	Items      int // what a delivered folder holds, at most CountLimit; only in Entries
}

// FileID is stable for a file name, so a listing and a later read or delete agree on the file.
func FileID(name string) string {
	sum := sha256.Sum256([]byte(name))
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

func deliveredName(name string) bool {
	return name != "" && !strings.HasPrefix(name, ".") && len(name) <= 255 && utf8.ValidString(name) && !strings.ContainsAny(name, "/\\\x00")
}

// delivered lists the files and folders delivered to the Inbox folder, newest first; at most ScanLimit entries are read.
// Hidden files (the receipt journal and partial downloads), links and special files are not Inbox files.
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
		if info, err := entry.Info(); err == nil && !sharedfolder.HiddenAttribute(info) {
			files = append(files, fileOf(info))
		}
	}
	slices.SortFunc(files, func(a, b File) int {
		return cmp.Or(b.ReceivedAt.Compare(a.ReceivedAt), strings.Compare(a.Name, b.Name))
	})
	return files, nil
}

func fileOf(info fs.FileInfo) File {
	file := File{ID: FileID(info.Name()), Name: info.Name(), Size: info.Size(), ReceivedAt: info.ModTime().UTC(), Folder: info.IsDir()}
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

// Those lists the delivered files and folders that have one of these ids, newest first; the others are gone.
func Those(root string, ids []string) ([]File, error) {
	inbox, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer inbox.Close()
	files, err := delivered(inbox)
	return slices.DeleteFunc(files, func(file File) bool { return !slices.Contains(ids, file.ID) }), err
}

func countItems(inbox *os.Root, name string) int {
	folder, _, err := sharedfolder.OpenEntry(inbox, name)
	if err != nil {
		return 0
	}
	defer folder.Close()
	infos, _ := sharedfolder.List(folder, CountLimit)
	return len(infos)
}

// Find resolves an id to the delivered file or folder by looking at the Inbox folder, never at a path the caller supplied.
func Find(root, id string) (File, error) {
	inbox, file, err := find(root, id)
	if err != nil {
		return File{}, err
	}
	return file, inbox.Close()
}

// find is Find with the Inbox folder left open.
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
	if err == nil {
		err = ErrFileNotFound
	}
	return nil, File{}, errors.Join(err, inbox.Close())
}

// OpenFolder opens a delivered folder; a link put in its place is refused. The caller closes it.
func OpenFolder(root, id string) (*os.Root, File, error) {
	inbox, file, err := find(root, id)
	if err != nil {
		return nil, File{}, err
	}
	defer inbox.Close()
	if !file.Folder {
		return nil, File{}, ErrFileNotFound
	}
	folder, err := sharedfolder.Enter(inbox, file.Name)
	if err != nil {
		return nil, File{}, ErrFileNotFound
	}
	return folder, file, nil
}

// Open opens a delivered file for reading; a folder is not one, and a link put in the file's place is refused.
func Open(root, id string) (*os.File, File, error) {
	inbox, file, err := find(root, id)
	if err != nil {
		return nil, File{}, err
	}
	defer inbox.Close()
	if file.Folder {
		return nil, File{}, ErrFileNotFound
	}
	return opened(sharedfolder.OpenEntry(inbox, file.Name))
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
	handle, info, err := sharedfolder.Open(folder, cmp.Or(path, "."))
	if err != nil {
		return nil, 0, ErrFileNotFound
	}
	defer handle.Close()
	if !info.IsDir() {
		return nil, 0, ErrFileNotFound
	}
	infos, err := sharedfolder.List(handle, ScanLimit)
	if err != nil {
		return nil, 0, err
	}
	files := make([]File, 0, len(infos))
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
	return files[:min(len(files), limit)], len(files), nil
}

// Size is a delivered file's size, or that of all the files in a delivered folder.
func Size(root, id string) (int64, error) {
	file, err := Find(root, id)
	if err != nil || !file.Folder {
		return file.Size, err
	}
	folder, _, err := OpenFolder(root, id)
	if err != nil {
		return 0, err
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

// Remove deletes one delivered file, or a delivered folder with everything in it; the receipt journal is left as it is.
// Links inside the folder are deleted, never what they point to.
func Remove(root, id string) error {
	inbox, file, err := find(root, id)
	if err != nil {
		return err
	}
	defer inbox.Close()
	info, err := inbox.Lstat(file.Name)
	if err != nil || file.Folder && info.Mode().Type() != fs.ModeDir || !file.Folder && !info.Mode().IsRegular() {
		return ErrFileNotFound
	}
	if file.Folder {
		return inbox.RemoveAll(file.Name)
	}
	if err := inbox.Remove(file.Name); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return ErrFileNotFound
}
