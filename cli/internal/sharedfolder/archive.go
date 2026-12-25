package sharedfolder

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// ErrChanged means a file is no longer the one an Archive was laid out with.
var ErrChanged = errors.New("the folder changed while it was read")

// Archive is the tar of everything shared in a folder, as a layout: which bytes of it are which file's. Any part can be
// read on its own, in any order, straight from the files, so a browser downloads a folder in ranges as it does a file and
// nothing is packed to disk first. (pb send streams a folder as a tar too, but only from its start.) It holds no open file.
type Archive struct {
	Size int64
	// Tag names the content: it changes when a file in the folder is added, removed, resized or written.
	Tag     string
	entries []archiveEntry
	starts  []int64 // where each entry's header begins
}

type archiveEntry struct {
	name     string
	dir      bool
	size     int64
	modified time.Time
}

const tarBlock = 512

// ScanArchive lays out the archive of folder.
func ScanArchive(folder *os.Root) (*Archive, error) {
	archive, digest := &Archive{}, sha256.New()
	err := Walk(folder, func(name string, _ fs.FileInfo) error {
		// Not the listing's: Windows updates that one late, and the size and time must be those of the open file.
		info, err := folder.Lstat(filepath.FromSlash(name))
		if err != nil || !Visible(info) {
			return errors.Join(ErrChanged, err)
		}
		entry := archiveEntry{name: name, dir: info.IsDir(), modified: info.ModTime()}
		if !entry.dir {
			entry.size = info.Size()
		}
		header, err := entry.header()
		if err != nil {
			return err
		}
		archive.entries = append(archive.entries, entry)
		archive.starts = append(archive.starts, archive.Size)
		archive.Size += int64(len(header)) + (entry.size+tarBlock-1)/tarBlock*tarBlock
		fmt.Fprintf(digest, "%q %t %d %d\n", name, entry.dir, entry.size, entry.modified.UnixNano())
		return nil
	})
	if err != nil {
		return nil, err
	}
	archive.Size += 2 * tarBlock // the end of a tar
	archive.Tag = hex.EncodeToString(digest.Sum(nil)[:16])
	return archive, nil
}

func (e archiveEntry) header() ([]byte, error) {
	header := tar.Header{Name: e.name, ModTime: e.modified.Truncate(time.Second), Typeflag: tar.TypeReg, Mode: 0o644, Size: e.size}
	if e.dir {
		header.Name, header.Typeflag, header.Mode = e.name+"/", tar.TypeDir, 0o755
	}
	var out bytes.Buffer
	err := tar.NewWriter(&out).WriteHeader(&header)
	return out.Bytes(), err
}

// ArchiveReader reads an archive from its folder, one caller at a time. Close closes both.
type ArchiveReader struct {
	archive *Archive
	folder  *os.Root
	file    *os.File
	index   int // whose file is open
}

func (a *Archive) Reader(folder *os.Root) *ArchiveReader {
	return &ArchiveReader{archive: a, folder: folder}
}

// ReadAt fails with ErrChanged when a file is no longer the one that was laid out.
func (r *ArchiveReader) ReadAt(p []byte, offset int64) (int, error) {
	if offset < 0 {
		return 0, fs.ErrInvalid
	}
	read := 0
	for read < len(p) {
		at := offset + int64(read)
		if at >= r.archive.Size {
			return read, io.EOF
		}
		n, err := r.readPart(p[read:], at)
		read += n
		if err != nil {
			return read, err
		}
	}
	return read, nil
}

// readPart reads from one header, one file's content or the zeros behind it, whichever at lies in.
func (r *ArchiveReader) readPart(p []byte, at int64) (int, error) {
	index := sort.Search(len(r.archive.starts), func(i int) bool { return r.archive.starts[i] > at }) - 1
	end := r.archive.Size
	if index+1 < len(r.archive.starts) {
		end = r.archive.starts[index+1]
	}
	if index >= 0 {
		entry := r.archive.entries[index]
		header, err := entry.header()
		if err != nil {
			return 0, err
		}
		at -= r.archive.starts[index]
		end -= r.archive.starts[index]
		if at < int64(len(header)) {
			return copy(p, header[at:]), nil
		}
		at -= int64(len(header))
		end -= int64(len(header))
		if at < entry.size {
			return r.readFile(p[:min(int64(len(p)), entry.size-at)], index, at)
		}
	}
	zeros := p[:min(int64(len(p)), end-at)]
	clear(zeros)
	return len(zeros), nil
}

func (r *ArchiveReader) readFile(p []byte, index int, at int64) (int, error) {
	entry := r.archive.entries[index]
	if r.file == nil || r.index != index {
		r.closeFile()
		file, opened, err := Open(r.folder, entry.name)
		if errors.Is(err, fs.ErrNotExist) {
			return 0, ErrChanged
		}
		if err != nil {
			return 0, err
		}
		if opened.Size() != entry.size || !opened.ModTime().Equal(entry.modified) {
			file.Close()
			return 0, ErrChanged
		}
		r.file, r.index = file, index
	}
	n, err := r.file.ReadAt(p, at)
	if n == len(p) {
		return n, nil
	}
	if err == io.EOF {
		err = ErrChanged
	}
	return n, err
}

func (r *ArchiveReader) closeFile() {
	if r.file != nil {
		_ = r.file.Close()
		r.file = nil
	}
}

func (r *ArchiveReader) Close() error {
	r.closeFile()
	return r.folder.Close()
}
