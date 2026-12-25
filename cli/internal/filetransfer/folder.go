package filetransfer

import (
	"archive/tar"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/sharedfolder"
	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
)

// A folder is sent as one transfer whose bytes are a tar stream of its files and folders, written while it is sent
// (no temporary copy) and unpacked by the receiver into a folder of the same name in its Inbox. One transfer means the
// whole existing path applies unchanged: approval, the size limits of the transfer mode (on the total), resume from the
// committed offset, digest check and all-or-nothing publication. Prior art: magic-wormhole sends a folder as one zip
// (src/wormhole/cli/cmd_send.py make_zipfile) and croc zips it too (--zip); rsync skips what is not a regular file
// ("skipping non-regular file", flist.c) unless asked to copy links. Taildrop sends files only.

// SkippedEntry is something inside a folder that is not sent: links and special files, the same on every OS.
type SkippedEntry struct {
	Path string // slash-separated, relative to the folder
	Kind string // "symbolic link" or "special file"
}

// RenamedEntry is a file or folder inside a folder that is sent under another name the receiver can store.
type RenamedEntry struct {
	From, To string // slash-separated, relative to the folder
}

// Folder describes a folder source: what the receiver will be asked to store, and what was left out.
type Folder struct {
	Paths   []string // slash-separated path of every file and folder inside, in sending order
	Files   int
	Skipped []SkippedEntry
	Renamed []RenamedEntry
}

// FolderEntriesError is a folder with more files and folders than one send carries. Nothing was sent.
type FolderEntriesError struct {
	Path  string
	Limit int
}

func (e *FolderEntriesError) Error() string {
	return fmt.Sprintf("%s holds more than %d files and folders", e.Path, e.Limit)
}

// folderEntryLimit is replaced by tests to avoid making a hundred thousand files.
var folderEntryLimit = transfername.MaxFolderEntries

// SourceChangedError is a file inside a folder that was replaced, shrank or grew while the folder was being sent.
// Nothing is delivered; sending again describes the folder as it is then.
type SourceChangedError struct{ Path string }

func (e *SourceChangedError) Error() string { return e.Path + " changed while sending" }

type folderEntry struct {
	rel  string // on disk
	sent string // in the stream: rel with each part renamed for the receiver
	dir  bool
	size int64
}

// scanFolder lists what a folder holds in a fixed order (directories before their contents, names sorted), so the same
// folder always streams the same bytes, which resume relies on. opened, when set, is root itself, listed in its place.
func scanFolder(root string, opened *os.Root, rename func(string) string) ([]folderEntry, *Folder, error) {
	var entries []folderEntry
	folder := &Folder{}
	visit := func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		sent := sentPath(rel, rename)
		switch {
		case d.IsDir():
			entries = append(entries, folderEntry{rel: rel, sent: sent, dir: true})
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			entries = append(entries, folderEntry{rel: rel, sent: sent, size: info.Size()})
			folder.Files++
		case d.Type()&fs.ModeSymlink != 0:
			folder.Skipped = append(folder.Skipped, SkippedEntry{Path: rel, Kind: "symbolic link"})
			return nil
		default:
			folder.Skipped = append(folder.Skipped, SkippedEntry{Path: rel, Kind: "special file"})
			return nil
		}
		if len(entries) > folderEntryLimit {
			return &FolderEntriesError{Path: root, Limit: folderEntryLimit}
		}
		folder.add(rel, sent)
		return nil
	}
	var err error
	if opened != nil {
		err = fs.WalkDir(opened.FS(), ".", visit)
	} else {
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			return visit(filepath.ToSlash(relative), d, nil)
		})
	}
	return entries, folder, err
}

// ContentSize is the bytes of the regular files under absolute paths, reading no file. A path that cannot be read
// counts 0: Prepare names it afterwards.
func ContentSize(paths []string) int64 {
	var total int64
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			// Followed, as Prepare follows a link given on the command line.
			if path, err = filepath.EvalSymlinks(path); err == nil {
				info, err = os.Lstat(path)
			}
		}
		switch {
		case err != nil:
		case info.IsDir():
			if entries, _, err := scanFolder(path, nil, nil); err == nil {
				for _, entry := range entries {
					total += entry.size
				}
			}
		case info.Mode().IsRegular():
			total += info.Size()
		}
	}
	return total
}

// sentPath is rel with each part renamed for the receiver.
func sentPath(rel string, rename func(string) string) string {
	if rename == nil {
		return rel
	}
	parts := strings.Split(rel, "/")
	for i := range parts {
		parts[i] = rename(parts[i])
	}
	return strings.Join(parts, "/")
}

func (f *Folder) add(rel, sent string) {
	f.Paths = append(f.Paths, sent)
	if sent != rel && filepath.Base(sent) != filepath.Base(rel) {
		f.Renamed = append(f.Renamed, RenamedEntry{From: rel, To: sent})
	}
}

// folderStream is the tar of a folder as a ReadSeeker: reading starts a writer that walks the entries once; seeking
// forward discards, seeking back starts over. Resume seeks to the committed offset, which costs one read of the data
// before it (what the hashing pass already paid), never a copy on disk.
type folderStream struct {
	root    string
	entries []folderEntry
	// open opens an entry of a folder that has no path here (PickedFolder) or is never read by path (Limits.Inside);
	// nil reads it below root.
	open   func(rel string) (*os.File, error)
	mu     sync.Mutex
	pos    int64
	reader *io.PipeReader
}

func (s *folderStream) Read(p []byte) (int, error) {
	s.mu.Lock()
	if s.reader == nil {
		reader, writer := io.Pipe()
		s.reader = reader
		go func() { writer.CloseWithError(s.writeFolderTar(writer)) }()
	}
	reader := s.reader
	s.mu.Unlock()
	// Never under the lock: a Close from another goroutine must be able to unblock this read.
	n, err := reader.Read(p)
	s.mu.Lock()
	if s.reader == reader {
		s.pos += int64(n)
	}
	s.mu.Unlock()
	return n, err
}

func (s *folderStream) position() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pos
}

func (s *folderStream) Seek(offset int64, whence int) (int64, error) {
	if whence != io.SeekStart || offset < 0 {
		return 0, errors.New("folder stream: only seeking from the start is supported")
	}
	if offset < s.position() {
		_ = s.Close()
	}
	if pos := s.position(); offset > pos {
		if _, err := io.CopyN(io.Discard, s, offset-pos); err != nil {
			return s.position(), err
		}
	}
	return s.position(), nil
}

// Close stops the tar writer, which may be blocked on a full pipe (that also releases the file it was copying), and
// rewinds. Safe to repeat and to call while another goroutine is reading: an abandoned send ends the stream at once
// instead of holding the goroutine and the open file until the batch is closed.
func (s *folderStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reader != nil {
		_ = s.reader.CloseWithError(io.ErrClosedPipe)
		s.reader = nil
	}
	s.pos = 0
	return nil
}

func (s *folderStream) writeFolderTar(w io.Writer) error {
	archive := tar.NewWriter(w)
	for _, entry := range s.entries {
		if err := archive.WriteHeader(transfername.FolderHeader(entry.sent, entry.dir, entry.size)); err != nil {
			return err
		}
		if entry.dir {
			continue
		}
		var err error
		if s.open != nil {
			err = copyPickedFile(archive, entry, s.open)
		} else {
			err = copyFolderFile(archive, filepath.Join(s.root, filepath.FromSlash(entry.rel)), entry.size)
		}
		if err != nil {
			return err
		}
	}
	return archive.Close()
}

// copyFolderFile writes exactly size bytes of a regular file; a file that was replaced, shrank or grew since the scan
// fails the send instead of sending bytes the manifest does not describe.
func copyFolderFile(w io.Writer, path string, size int64) error {
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() {
		return &SourceChangedError{Path: path}
	}
	file, err := openSourceFile(path)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) || opened.Size() != size {
		return &SourceChangedError{Path: path}
	}
	if _, err := io.CopyN(w, file, size); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}

// enter opens the folder at rel, slash-separated below top, refusing a link at every step. The caller closes it.
func enter(top *os.Root, rel string) (*os.Root, error) {
	dir := top
	for part := range strings.SplitSeq(rel, "/") {
		next, err := sharedfolder.Enter(dir, part)
		if dir != top {
			dir.Close()
		}
		if err != nil {
			return nil, err
		}
		dir = next
	}
	return dir, nil
}

// openBelow is folderStream.open for the folder at rel below top, which is path on disk: every step from top to the file
// is opened again without following a link, so one put there since the scan, on the folder or inside it, fails the send.
func openBelow(top *os.Root, rel, path string) func(string) (*os.File, error) {
	return func(entry string) (file *os.File, err error) {
		full := rel + "/" + entry
		at := strings.LastIndexByte(full, '/')
		dir, err := enter(top, full[:at])
		if err == nil {
			file, _, err = sharedfolder.OpenEntry(dir, full[at+1:])
			dir.Close()
		}
		if errors.Is(err, fs.ErrNotExist) {
			err = &SourceChangedError{Path: filepath.Join(path, filepath.FromSlash(entry))}
		}
		return file, err
	}
}

// prepareFolder opens a folder for sending: it scans it, hashes the tar stream once (bounded by the file limit, since the
// folder is one transfer) and leaves a stream positioned at the start.
// With top (Limits.Inside) it is the folder at rel below it, and nothing of it is read by path.
func prepareFolder(path string, limits Limits, top *os.Root, rel string) (Source, error) {
	name := filepath.Base(path)
	if filepath.Dir(path) == path {
		return Source{}, fmt.Errorf("%s is a drive or file system root; send a folder inside it", path)
	}
	var opened *os.Root
	if top != nil {
		entered, err := enter(top, rel)
		if err != nil {
			return Source{}, fmt.Errorf("open folder %s: %w", path, err)
		}
		defer entered.Close()
		opened = entered
	}
	entries, folder, err := scanFolder(path, opened, limits.Rename)
	if err != nil {
		var tooMany *FolderEntriesError
		if errors.As(err, &tooMany) {
			return Source{}, err
		}
		return Source{}, fmt.Errorf("read folder %s: %w", path, err)
	}
	var content int64
	for _, entry := range entries {
		content += entry.size
	}
	if content > limits.MaxFileBytes {
		return Source{}, &LimitError{Scope: LimitFileBytes, Name: name, Value: content, Limit: limits.MaxFileBytes}
	}
	stream := &folderStream{root: path, entries: entries}
	if top != nil {
		stream.open = openBelow(top, rel, path)
	}
	return folderSource(name, stream, folder, limits)
}

// folderSource hashes the stream once, at most limits.MaxFileBytes of it, and leaves it at the start.
func folderSource(name string, stream *folderStream, folder *Folder, limits Limits) (Source, error) {
	maxBytes := limits.MaxFileBytes
	hash := sha256.New()
	read, err := io.CopyBuffer(hash, io.LimitReader(limits.until(stream), maxBytes+1), make([]byte, 32<<10))
	if err == nil && read > maxBytes {
		err = &LimitError{Scope: LimitFileBytes, Name: name, Value: read, Limit: maxBytes}
	}
	if err != nil {
		_ = stream.Close()
		return Source{}, err
	}
	if _, err := stream.Seek(0, io.SeekStart); err != nil {
		return Source{}, err
	}
	var digest [sha256.Size]byte
	copy(digest[:], hash.Sum(nil))
	return Source{Basename: name, Size: read, SHA256: digest, Reader: stream, Folder: folder, guard: &sourceGuard{reader: stream}}, nil
}
