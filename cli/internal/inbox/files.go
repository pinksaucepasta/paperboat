package inbox

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
)

const (
	// ScanLimit bounds the directory entries read, so a huge folder cannot stall a caller.
	ScanLimit = 5000
	// CountLimit is the most entries of a received folder that are counted: a folder that holds more says so many.
	CountLimit = 1000
	// maxFolderDepth bounds how deep inside a received folder a path may reach.
	maxFolderDepth = 64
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

// list reads one folder level: regular files and folders. Hidden names (the receipt journal, partial downloads), links and
// special files are left out, and so is what Paperboat could not name in a request.
func list(folder *os.Root) ([]File, error) {
	handle, err := folder.Open(".")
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
		if !deliveredName(entry.Name()) {
			continue
		}
		info, err := folder.Lstat(entry.Name())
		if err != nil || !info.IsDir() && !info.Mode().IsRegular() {
			continue
		}
		file := File{ID: FileID(entry.Name()), Name: entry.Name(), ReceivedAt: info.ModTime().UTC(), Folder: info.IsDir()}
		if !file.Folder {
			file.Size = info.Size()
		}
		files = append(files, file)
	}
	return files, nil
}

// Entries lists the files and folders delivered to the Inbox folder, newest first, at most limit of them, and how many
// there are (the scan stops at ScanLimit entries).
func Entries(root string, limit int) ([]File, int, error) {
	inbox, err := os.OpenRoot(root)
	if err != nil {
		return nil, 0, err
	}
	defer inbox.Close()
	files, err := list(inbox)
	if err != nil {
		return nil, 0, err
	}
	newestFirst(files)
	total := len(files)
	files = files[:min(total, limit)]
	for i, file := range files {
		if file.Folder {
			files[i].Items = countItems(inbox, file.Name)
		}
	}
	return files, total, nil
}

func newestFirst(files []File) {
	sort.Slice(files, func(i, j int) bool {
		if !files[i].ReceivedAt.Equal(files[j].ReceivedAt) {
			return files[i].ReceivedAt.After(files[j].ReceivedAt)
		}
		return files[i].Name < files[j].Name
	})
}

func countItems(parent *os.Root, name string) int {
	folder, err := enter(parent, name)
	if err != nil {
		return 0
	}
	defer folder.Close()
	handle, err := folder.Open(".")
	if err != nil {
		return 0
	}
	defer handle.Close()
	names, _ := handle.Readdirnames(CountLimit)
	count := 0
	for _, name := range names {
		if deliveredName(name) {
			count++
		}
	}
	return count
}

// Files lists the delivered files without the folders, newest first.
func Files(root string) ([]File, error) {
	inbox, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer inbox.Close()
	files, err := list(inbox)
	files = slices.DeleteFunc(files, func(file File) bool { return file.Folder })
	newestFirst(files)
	return files, err
}

// FolderEntries lists one level of a delivered folder: the folder id names, or the one at path inside it (slash-separated,
// "" for the folder itself). Folders come first, then by name; at most limit entries, and how many there are.
func FolderEntries(root, id, path string, limit int) ([]File, int, error) {
	folder, _, err := OpenFolder(root, id, path)
	if err != nil {
		return nil, 0, err
	}
	defer folder.Close()
	files, err := list(folder)
	if err != nil {
		return nil, 0, err
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].Folder != files[j].Folder {
			return files[i].Folder
		}
		return files[i].Name < files[j].Name
	})
	return files[:min(len(files), limit)], len(files), nil
}

// Find resolves an id to the delivered file or folder by looking at the Inbox folder, never at a path the caller supplied.
func Find(root, id string) (File, error) {
	if !ValidFileID(id) {
		return File{}, ErrFileNotFound
	}
	inbox, err := os.OpenRoot(root)
	if err != nil {
		return File{}, err
	}
	defer inbox.Close()
	entries, err := list(inbox)
	if err != nil {
		return File{}, err
	}
	for _, entry := range entries {
		if entry.ID == id {
			return entry, nil
		}
	}
	return File{}, ErrFileNotFound
}

// parts splits a path inside a delivered folder. Every part is a plain name (not hidden, no "..", nothing absolute, no
// drive, stream or device name on Windows), so the path can only go down.
func parts(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	if transfername.FolderPathRefusal(runtime.GOOS, path) != "" {
		return nil, ErrFileNotFound
	}
	names := strings.Split(path, "/")
	if len(names) > maxFolderDepth {
		return nil, ErrFileNotFound
	}
	for _, name := range names {
		if !deliveredName(name) || !filepath.IsLocal(name) {
			return nil, ErrFileNotFound
		}
	}
	return names, nil
}

// enter opens the folder name in parent. A link is refused, also one put in the folder's place between the check and the
// open, and nothing opened from the answer can lie outside it (os.Root).
func enter(parent *os.Root, name string) (*os.Root, error) {
	before, err := parent.Lstat(name)
	if err != nil || !before.IsDir() {
		return nil, ErrFileNotFound
	}
	folder, err := parent.OpenRoot(name)
	if err != nil {
		return nil, ErrFileNotFound
	}
	opened, err := folder.Stat(".")
	if err != nil || !os.SameFile(before, opened) {
		folder.Close()
		return nil, ErrFileNotFound
	}
	return folder, nil
}

// descend opens the folder at names below the Inbox folder, one level at a time.
func descend(root string, names []string) (*os.Root, error) {
	folder, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		next, err := enter(folder, name)
		folder.Close()
		if err != nil {
			return nil, err
		}
		folder = next
	}
	return folder, nil
}

// OpenFolder opens a delivered folder, or the folder at path inside it. The caller closes it.
func OpenFolder(root, id, path string) (*os.Root, File, error) {
	names, err := parts(path)
	if err != nil {
		return nil, File{}, err
	}
	entry, err := Find(root, id)
	if err != nil {
		return nil, File{}, err
	}
	if !entry.Folder {
		return nil, File{}, ErrFileNotFound
	}
	folder, err := descend(root, append([]string{entry.Name}, names...))
	if err != nil {
		return nil, File{}, err
	}
	if len(names) > 0 {
		entry = File{Name: names[len(names)-1], Folder: true}
	}
	return folder, entry, nil
}

// Open opens a delivered file for reading; a folder is not one.
func Open(root, id string) (*os.File, File, error) {
	entry, err := Find(root, id)
	if err != nil {
		return nil, File{}, err
	}
	if entry.Folder {
		return nil, File{}, ErrFileNotFound
	}
	inbox, err := os.OpenRoot(root)
	if err != nil {
		return nil, File{}, err
	}
	defer inbox.Close()
	return openFile(inbox, entry.Name)
}

// OpenInFolder opens the file at path inside a delivered folder for reading.
func OpenInFolder(root, id, path string) (*os.File, File, error) {
	above, name := "", path
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		above, name = path[:i], path[i+1:]
	}
	if names, err := parts(path); err != nil || len(names) == 0 {
		return nil, File{}, ErrFileNotFound
	}
	folder, _, err := OpenFolder(root, id, above)
	if err != nil {
		return nil, File{}, err
	}
	defer folder.Close()
	return openFile(folder, name)
}

// openFile opens the regular file name in folder. A link is refused, also one put in the file's place between the check
// and the open.
func openFile(folder *os.Root, name string) (*os.File, File, error) {
	before, err := folder.Lstat(name)
	if err != nil || !before.Mode().IsRegular() {
		return nil, File{}, ErrFileNotFound
	}
	handle, err := folder.Open(name)
	if err != nil {
		return nil, File{}, ErrFileNotFound
	}
	info, err := handle.Stat()
	if err != nil || !os.SameFile(before, info) {
		handle.Close()
		return nil, File{}, ErrFileNotFound
	}
	return handle, File{ID: FileID(name), Name: name, Size: info.Size(), ReceivedAt: info.ModTime().UTC()}, nil
}

// Remove deletes one delivered file, or a delivered folder with everything in it; the receipt journal is left as it is.
// Links inside the folder are deleted, never what they point to.
func Remove(root, id string) error {
	entry, err := Find(root, id)
	if err != nil {
		return err
	}
	inbox, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer inbox.Close()
	info, err := inbox.Lstat(entry.Name)
	if err != nil || info.IsDir() != entry.Folder || !info.IsDir() && !info.Mode().IsRegular() {
		return ErrFileNotFound
	}
	if entry.Folder {
		return inbox.RemoveAll(entry.Name)
	}
	if err := inbox.Remove(entry.Name); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrFileNotFound
		}
		return err
	}
	return nil
}
