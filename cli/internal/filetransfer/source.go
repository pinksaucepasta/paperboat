package filetransfer

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/sharedfolder"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// DefaultMaxBatchFiles bounds the top-level entries of one send (a sanity bound; sizes are the real limit).
const DefaultMaxBatchFiles = 10_000

type Limits struct {
	MaxFileBytes  int64
	MaxBatchFiles int
	MaxBatchBytes int64
	// Rename, when set, gives the name each file and folder is sent under (the receiver's storable form); nil keeps names.
	Rename func(name string) string
	// Inside, when set, is a folder nothing sent may leave: the one path is slash-separated inside it, and no element of
	// it may be a link or a special file, also one put there meanwhile. A machine sends an item of its Inbox for somebody so.
	Inside string
	// ctx, when set, ends the hashing (PrepareInside).
	ctx context.Context
}

// until is reader until the caller of Prepare is gone.
func (l Limits) until(reader io.Reader) io.Reader {
	if l.ctx == nil {
		return reader
	}
	return &contextReader{ctx: l.ctx, reader: reader}
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

type PreparedBatch struct {
	Sources []Source
	files   []*os.File
	streams []io.Closer // folder streams
}

// Scopes of a transfer limit.
const (
	LimitFileBytes  = "file_bytes"
	LimitBatchFiles = "batch_files"
	LimitBatchBytes = "batch_bytes"
)

// LimitError is a batch that exceeds the transfer policy. Nothing was sent; callers branch on it
// to tell the user which limit was hit and by how much.
type LimitError struct {
	Scope string
	Name  string // the file, for LimitFileBytes
	Value int64
	Limit int64
}

func (e *LimitError) Error() string {
	switch e.Scope {
	case LimitBatchFiles:
		return fmt.Sprintf("file batch contains %d files; limit is %d", e.Value, e.Limit)
	case LimitBatchBytes:
		return fmt.Sprintf("file batch is %d bytes; limit is %d", e.Value, e.Limit)
	}
	return fmt.Sprintf("file %s is %d bytes; limit is %d", e.Name, e.Value, e.Limit)
}

// AutomaticLimit is the largest Automatic transfer (2,000,000,000 bytes, PLAN 3b File transfer modes): the bound
// when a caller sets none. An Unlimited send passes its own larger limits.
const AutomaticLimit = int64(2_000_000_000)

// ValidateSources applies a server-returned policy to an already opened and
// hashed batch without reopening caller paths after an approval wait.
func ValidateSources(sources []Source, limits Limits) error {
	if limits.MaxFileBytes <= 0 {
		limits.MaxFileBytes = AutomaticLimit
	}
	if limits.MaxBatchFiles <= 0 {
		limits.MaxBatchFiles = DefaultMaxBatchFiles
	}
	if limits.MaxBatchBytes <= 0 {
		limits.MaxBatchBytes = AutomaticLimit
	}
	if len(sources) < 1 || len(sources) > limits.MaxBatchFiles {
		return &LimitError{Scope: LimitBatchFiles, Value: int64(len(sources)), Limit: int64(limits.MaxBatchFiles)}
	}
	var total int64
	for _, source := range sources {
		if source.Reader == nil || source.Size < 0 || source.Size > limits.MaxFileBytes {
			return &LimitError{Scope: LimitFileBytes, Name: source.Basename, Value: source.Size, Limit: limits.MaxFileBytes}
		}
		total += source.Size
		if total > limits.MaxBatchBytes {
			return &LimitError{Scope: LimitBatchBytes, Value: total, Limit: limits.MaxBatchBytes}
		}
	}
	return nil
}

func (b *PreparedBatch) Close() error {
	var result error
	for _, file := range b.files {
		result = errors.Join(result, file.Close())
	}
	for _, stream := range b.streams {
		result = errors.Join(result, stream.Close())
	}
	b.files, b.streams = nil, nil
	return result
}

// Copy is the same batch for another receiver, read apart from b, so both can be sent at once. Nothing is hashed again,
// except a folder in which rename gives other names than b has: names are part of a folder's stream. b stays open until
// every copy is closed.
func (b *PreparedBatch) Copy(rename func(name string) string) (*PreparedBatch, error) {
	copied := &PreparedBatch{Sources: make([]Source, 0, len(b.Sources))}
	for _, source := range b.Sources {
		original := cmp.Or(source.OriginalName, source.Basename)
		source.Basename = rename(original)
		source.OriginalName = renamedFrom(original, source.Basename)
		switch reader := source.Reader.(type) {
		case *folderStream:
			stream := &folderStream{root: reader.root, entries: slices.Clone(reader.entries), open: reader.open}
			copied.streams = append(copied.streams, stream)
			folder, changed := *source.Folder, false
			folder.Paths, folder.Renamed = nil, nil
			for i, entry := range stream.entries {
				sent := sentPath(entry.rel, rename)
				changed = changed || sent != entry.sent
				stream.entries[i].sent = sent
				folder.add(entry.rel, sent)
			}
			source.Reader, source.Folder = stream, &folder
			if changed {
				hash := sha256.New()
				size, err := io.Copy(hash, stream)
				if err == nil {
					_, err = stream.Seek(0, io.SeekStart)
				}
				if err != nil {
					return nil, errors.Join(err, copied.Close())
				}
				source.Size = size
				copy(source.SHA256[:], hash.Sum(nil))
			}
		case io.ReaderAt:
			source.Reader = io.NewSectionReader(reader, 0, source.Size)
		default:
			return nil, errors.Join(errors.New("a file of this send cannot be read twice"), copied.Close())
		}
		source.guard = &sourceGuard{reader: source.Reader}
		copied.Sources = append(copied.Sources, source)
	}
	return copied, nil
}

// NotSharedError is a path inside Limits.Inside that is not sent: nothing there, or a link or special file on its way.
type NotSharedError struct{ Path string }

func (e *NotSharedError) Error() string { return e.Path + " is not there or is a link" }
func (e *NotSharedError) Unwrap() error { return fs.ErrNotExist }

// NotRegularError is a source that is neither a regular file nor a folder: no symbolic links, no special files.
type NotRegularError struct {
	Path    string
	Symlink bool
}

func (e *NotRegularError) Error() string { return e.Path + " is not a regular file" }

func Prepare(paths []string, limits Limits) (*PreparedBatch, error) {
	if limits.MaxFileBytes <= 0 {
		limits.MaxFileBytes = AutomaticLimit
	}
	if limits.MaxBatchFiles <= 0 {
		limits.MaxBatchFiles = DefaultMaxBatchFiles
	}
	if limits.MaxBatchBytes <= 0 {
		limits.MaxBatchBytes = AutomaticLimit
	}
	if len(paths) < 1 || len(paths) > limits.MaxBatchFiles {
		return nil, &LimitError{Scope: LimitBatchFiles, Value: int64(len(paths)), Limit: int64(limits.MaxBatchFiles)}
	}
	batch := &PreparedBatch{Sources: make([]Source, 0, len(paths))}
	failed := true
	defer func() {
		if failed {
			_ = batch.Close()
		}
	}()
	var top *os.Root // Limits.Inside, opened: what is sent is opened below it, never by a path of its own
	lstat := os.Lstat
	if limits.Inside != "" {
		if len(paths) != 1 || !fs.ValidPath(paths[0]) || paths[0] == "." {
			return nil, fmt.Errorf("one relative path inside %s is sent, not %q", limits.Inside, paths)
		}
		opened, err := os.OpenRoot(limits.Inside)
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", limits.Inside, err)
		}
		top, lstat = opened, opened.Lstat
		batch.streams = append(batch.streams, top)
	}
	var total int64
	for _, path := range paths {
		var file *os.File // with top, what path names, opened already
		var before os.FileInfo
		var err error
		disk := path
		if top != nil {
			disk = filepath.Join(limits.Inside, filepath.FromSlash(path))
			if file, before, err = sharedfolder.Open(top, path); errors.Is(err, fs.ErrNotExist) {
				return nil, &NotSharedError{Path: disk}
			} else if err != nil {
				return nil, fmt.Errorf("open %s: %w", disk, err)
			}
			if before.IsDir() {
				_ = file.Close() // a folder is read entry by entry
			} else {
				batch.files = append(batch.files, file)
			}
		} else if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return nil, fmt.Errorf("invalid absolute file path %q", path)
		} else if before, err = os.Lstat(path); err != nil {
			return nil, fmt.Errorf("inspect file: %w", err)
		}
		basename := filepath.Base(path)
		sentName := basename
		if limits.Rename != nil {
			sentName = limits.Rename(basename)
		}
		if before.Mode()&os.ModeSymlink != 0 {
			// Like scp and cp, a link given on the command line sends what it points to, under the link's name.
			target, err := filepath.EvalSymlinks(path)
			if err != nil {
				return nil, fmt.Errorf("follow link %s: %w", path, err)
			}
			if target, err = filepath.Abs(target); err != nil {
				return nil, fmt.Errorf("follow link %s: %w", path, err)
			}
			path = filepath.Clean(target)
			if before, err = os.Lstat(path); err != nil {
				return nil, fmt.Errorf("inspect file: %w", err)
			}
		}
		if before.IsDir() {
			source, err := prepareFolder(disk, limits, top, path)
			if err != nil {
				return nil, err
			}
			source.Basename, source.OriginalName = sentName, renamedFrom(basename, sentName)
			batch.streams = append(batch.streams, source.Reader.(io.Closer))
			total += source.Size
			if total > limits.MaxBatchBytes {
				return nil, &LimitError{Scope: LimitBatchBytes, Value: total, Limit: limits.MaxBatchBytes}
			}
			batch.Sources = append(batch.Sources, source)
			continue
		}
		if before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
			return nil, &NotRegularError{Path: path, Symlink: before.Mode()&os.ModeSymlink != 0}
		}
		if file == nil {
			if file, err = openSourceFile(path); err != nil {
				return nil, fmt.Errorf("open file: %w", err)
			}
			batch.files = append(batch.files, file)
		}
		opened, err := file.Stat()
		if err != nil {
			return nil, fmt.Errorf("stat open file: %w", err)
		}
		if !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
			return nil, fmt.Errorf("file changed while opening: %s", path)
		}
		if opened.Size() < 0 || opened.Size() > limits.MaxFileBytes {
			return nil, &LimitError{Scope: LimitFileBytes, Name: basename, Value: opened.Size(), Limit: limits.MaxFileBytes}
		}
		total += opened.Size()
		if total > limits.MaxBatchBytes {
			return nil, &LimitError{Scope: LimitBatchBytes, Value: total, Limit: limits.MaxBatchBytes}
		}
		hash := sha256.New()
		read, err := io.CopyBuffer(hash, io.LimitReader(limits.until(file), limits.MaxFileBytes+1), make([]byte, 32<<10))
		if err != nil {
			return nil, fmt.Errorf("hash file: %w", err)
		}
		if read != opened.Size() {
			return nil, fmt.Errorf("file changed while hashing: %s", path)
		}
		after, err := lstat(path)
		if err != nil || after.Mode()&os.ModeSymlink != 0 || !os.SameFile(opened, after) {
			return nil, fmt.Errorf("file changed while hashing: %s", path)
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return nil, fmt.Errorf("rewind file: %w", err)
		}
		var digest [sha256.Size]byte
		copy(digest[:], hash.Sum(nil))
		batch.Sources = append(batch.Sources, Source{Basename: sentName, OriginalName: renamedFrom(basename, sentName), Size: read, SHA256: digest, Reader: file, guard: &sourceGuard{reader: file}})
	}
	failed = false
	return batch, nil
}

// PrepareInside is Prepare of the one file or folder at path, slash-separated inside root, opened through no link (see
// Limits.Inside): it is Sources[0], and reading it later never follows a link either. The end of ctx ends the hashing, not
// the later reading. The caller closes the batch.
func PrepareInside(ctx context.Context, root, path string, limits Limits) (*PreparedBatch, error) {
	if root == "" {
		return nil, errors.New("no folder to open the item inside")
	}
	limits.Inside, limits.ctx = root, ctx
	return Prepare([]string{path}, limits)
}

// PrepareDescriptors validates and hashes caller-owned descriptors without
// reopening their paths. Callers retain ownership of every file.
func PrepareDescriptors(paths []string, files []*os.File, limits Limits) ([]Source, error) {
	if len(paths) != len(files) || len(paths) == 0 {
		return nil, errors.New("file descriptors do not match paths")
	}
	if limits.MaxFileBytes <= 0 {
		limits.MaxFileBytes = AutomaticLimit
	}
	if limits.MaxBatchFiles <= 0 {
		limits.MaxBatchFiles = DefaultMaxBatchFiles
	}
	if limits.MaxBatchBytes <= 0 {
		limits.MaxBatchBytes = AutomaticLimit
	}
	if len(paths) > limits.MaxBatchFiles {
		return nil, &LimitError{Scope: LimitBatchFiles, Value: int64(len(paths)), Limit: int64(limits.MaxBatchFiles)}
	}
	sources := make([]Source, 0, len(paths))
	var total int64
	for index, path := range paths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || files[index] == nil {
			return nil, fmt.Errorf("invalid absolute file path %q", path)
		}
		pathInfo, err := os.Lstat(path)
		if err != nil || pathInfo.Mode()&os.ModeSymlink != 0 || !pathInfo.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", path)
		}
		opened, err := files[index].Stat()
		if err != nil || !opened.Mode().IsRegular() || !os.SameFile(pathInfo, opened) {
			return nil, fmt.Errorf("file changed while opening: %s", path)
		}
		if opened.Size() < 0 || opened.Size() > limits.MaxFileBytes {
			return nil, &LimitError{Scope: LimitFileBytes, Name: filepath.Base(path), Value: opened.Size(), Limit: limits.MaxFileBytes}
		}
		total += opened.Size()
		if total > limits.MaxBatchBytes {
			return nil, &LimitError{Scope: LimitBatchBytes, Value: total, Limit: limits.MaxBatchBytes}
		}
		if _, err := files[index].Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		hash := sha256.New()
		read, err := io.CopyBuffer(hash, io.LimitReader(files[index], limits.MaxFileBytes+1), make([]byte, 32<<10))
		if err != nil || read != opened.Size() {
			return nil, fmt.Errorf("file changed while hashing: %s", path)
		}
		after, err := os.Lstat(path)
		if err != nil || after.Mode()&os.ModeSymlink != 0 || !os.SameFile(opened, after) {
			return nil, fmt.Errorf("file changed while hashing: %s", path)
		}
		if _, err := files[index].Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		var digest [sha256.Size]byte
		copy(digest[:], hash.Sum(nil))
		sources = append(sources, Source{Basename: filepath.Base(path), Size: read, SHA256: digest, Reader: files[index], guard: &sourceGuard{reader: files[index]}})
	}
	return sources, nil
}

func NewBatchID() (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return "batch_" + id.String(), nil
}

// renamedFrom is the name on disk when a source is sent under another name, else "".
func renamedFrom(original, sent string) string {
	if original == sent {
		return ""
	}
	return original
}
