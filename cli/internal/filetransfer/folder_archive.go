package filetransfer

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
)

// FolderArchive is the tar pb send makes of a folder, as a layout: which bytes of it are which file's. Any part can be
// read on its own, in any order, straight from the files, so a browser downloads a folder in ranges as it does a file and
// nothing is packed to disk first. It holds no open file.
type FolderArchive struct {
	Size int64
	// Tag names the content: it changes when a file in the folder is added, removed, resized or written.
	Tag     string
	entries []folderEntry
	starts  []int64 // where each entry's header begins
}

const tarBlock = 512

// ScanFolderArchive lays out the archive of folder. Links and special files are left out, as pb send leaves them out.
func ScanFolderArchive(folder *os.Root) (*FolderArchive, error) {
	scan := folderScan{label: path.Base(folder.Name())}
	err := fs.WalkDir(folder.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil || rel == "." {
			return err
		}
		return scan.add(rel, d.Type(), func() (fs.FileInfo, error) { return folder.Lstat(rel) })
	})
	if err != nil {
		return nil, err
	}
	archive, digest := &FolderArchive{entries: scan.entries, starts: make([]int64, 0, len(scan.entries))}, sha256.New()
	for _, entry := range archive.entries {
		header, err := entry.headerBytes()
		if err != nil {
			return nil, err
		}
		archive.starts = append(archive.starts, archive.Size)
		archive.Size += int64(len(header)) + (entry.size+tarBlock-1)/tarBlock*tarBlock
		fmt.Fprintf(digest, "%q %t %d %d\n", entry.rel, entry.dir, entry.size, entry.modified.UnixNano())
	}
	archive.Size += 2 * tarBlock // the end of a tar
	archive.Tag = hex.EncodeToString(digest.Sum(nil)[:16])
	return archive, nil
}

func (e folderEntry) headerBytes() ([]byte, error) {
	var header bytes.Buffer
	err := tar.NewWriter(&header).WriteHeader(e.header())
	return header.Bytes(), err
}

// FolderArchiveReader reads an archive from its folder, one caller at a time. Close closes both.
type FolderArchiveReader struct {
	archive *FolderArchive
	folder  *os.Root
	file    *os.File
	index   int // whose file is open
}

func (a *FolderArchive) Reader(folder *os.Root) *FolderArchiveReader {
	return &FolderArchiveReader{archive: a, folder: folder}
}

// ReadAt fails with a SourceChangedError when a file is no longer the one that was laid out.
func (r *FolderArchiveReader) ReadAt(p []byte, offset int64) (int, error) {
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
func (r *FolderArchiveReader) readPart(p []byte, at int64) (int, error) {
	index := sort.Search(len(r.archive.starts), func(i int) bool { return r.archive.starts[i] > at }) - 1
	end := r.archive.Size
	if index+1 < len(r.archive.starts) {
		end = r.archive.starts[index+1]
	}
	if index >= 0 {
		entry := r.archive.entries[index]
		header, err := entry.headerBytes()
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

func (r *FolderArchiveReader) readFile(p []byte, index int, at int64) (int, error) {
	entry := r.archive.entries[index]
	if r.file == nil || r.index != index {
		r.closeFile()
		before, err := r.folder.Lstat(entry.rel)
		if err != nil || !before.Mode().IsRegular() {
			return 0, &SourceChangedError{Path: entry.rel}
		}
		file, err := r.folder.Open(entry.rel)
		if err != nil {
			return 0, fmt.Errorf("open %s: %w", entry.rel, err)
		}
		opened, err := file.Stat()
		if err != nil || !os.SameFile(before, opened) || opened.Size() != entry.size || !opened.ModTime().Equal(entry.modified) {
			file.Close()
			return 0, &SourceChangedError{Path: entry.rel}
		}
		r.file, r.index = file, index
	}
	n, err := r.file.ReadAt(p, at)
	if n == len(p) {
		return n, nil
	}
	if err == io.EOF {
		err = &SourceChangedError{Path: entry.rel}
	}
	return n, err
}

func (r *FolderArchiveReader) closeFile() {
	if r.file != nil {
		_ = r.file.Close()
		r.file = nil
	}
}

func (r *FolderArchiveReader) Close() error {
	r.closeFile()
	return r.folder.Close()
}
