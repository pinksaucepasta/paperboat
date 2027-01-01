package sharedfolder

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/zipfolder"
)

// ErrChanged means a file is no longer the one an Archive was laid out with.
var ErrChanged = zipfolder.ErrChanged

// Source is one folder, or one file, that an Archive packs. One of Folder and File opens it; the Archive closes it.
type Source struct {
	Name   string // its name at the top of the archive
	Folder func() (*os.Root, error)
	File   func() (*os.File, error)
}

// Archive is the zip of everything shared in its sources, as a layout (zipfolder): any part of it can be read on its own,
// in any order, straight from the files, so a browser downloads a folder in ranges as it does a file and nothing is
// packed to disk first. It holds no open file.
type Archive struct {
	Size int64
	// Tag names the content: it changes when a file is added, removed, resized or written.
	Tag     string
	layout  *zipfolder.Archive
	sources []Source
	files   []archiveFile // where each entry of the layout is
}

type archiveFile struct {
	source   int
	path     string // inside the source's folder, "" for the source itself
	size     int64
	modified time.Time
}

// ScanArchive lays out the archive of sources: each under its name, a folder with everything shared in it.
func ScanArchive(sources ...Source) (*Archive, error) {
	archive, digest := &Archive{sources: sources}, sha256.New()
	var entries []zipfolder.Entry
	for i, source := range sources {
		err := source.scan(func(name string, info fs.FileInfo) {
			entry := zipfolder.Entry{Name: path.Join(source.Name, name), Dir: info.IsDir(), Modified: info.ModTime()}
			if !entry.Dir {
				entry.Size = info.Size()
			}
			entries = append(entries, entry)
			archive.files = append(archive.files, archiveFile{source: i, path: name, size: entry.Size, modified: entry.Modified})
			fmt.Fprintf(digest, "%q %t %d %d\n", entry.Name, entry.Dir, entry.Size, entry.Modified.UnixNano())
		})
		if err != nil {
			return nil, err
		}
	}
	layout, err := zipfolder.New(entries)
	if err != nil {
		return nil, err
	}
	archive.layout, archive.Size = layout, layout.Size()
	archive.Tag = hex.EncodeToString(digest.Sum(nil)[:16])
	return archive, nil
}

// sumBytes is one record of a sums file: a file's index in the archive, its crc, and the crc of those two.
const sumBytes = 12

// KeepSums takes the crcs of the files an archive of this Tag had read before from the file at path, and adds those this one
// reads, so a download that goes on after a restart does not read a huge folder again. Without the file it reads them again.
// Call it before the first Reader.
func (a *Archive) KeepSums(path string) error {
	kept, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	whole := 0
	for ; len(kept)-whole >= sumBytes; whole += sumBytes {
		record := kept[whole : whole+sumBytes]
		if crc32.ChecksumIEEE(record[:8]) != binary.LittleEndian.Uint32(record[8:]) {
			break
		}
		a.layout.Known(int(binary.LittleEndian.Uint32(record)), binary.LittleEndian.Uint32(record[4:]))
	}
	if whole < len(kept) { // cut off by a crash
		if err := os.Truncate(path, int64(whole)); err != nil {
			return err
		}
	}
	a.layout.Summed = func(index int, crc uint32) {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return // it is read again
		}
		record := binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, uint32(index)), crc)
		_, _ = file.Write(binary.LittleEndian.AppendUint32(record, crc32.ChecksumIEEE(record)))
		_ = file.Close()
	}
	return nil
}

// scan visits what the source puts into an archive: itself, then everything shared in it.
func (s Source) scan(add func(name string, info fs.FileInfo)) error {
	if s.File != nil {
		file, err := s.File()
		if err != nil {
			return err
		}
		defer file.Close()
		info, err := file.Stat()
		if err == nil {
			add("", info)
		}
		return err
	}
	folder, err := s.Folder()
	if err != nil {
		return err
	}
	defer folder.Close()
	info, err := folder.Lstat(".")
	if err != nil {
		return err
	}
	add("", info)
	return Walk(folder, func(name string, _ fs.FileInfo) error {
		// Not the listing's: Windows updates that one late, and the size and time must be those of the open file.
		info, err := folder.Lstat(filepath.FromSlash(name))
		if err != nil || !Visible(info) {
			return errors.Join(ErrChanged, err)
		}
		add(name, info)
		return nil
	})
}

// Sub opens the shared folder at name inside folder ("." is folder itself) as a Root of its own. The caller closes it.
func Sub(folder *os.Root, name string) (*os.Root, error) {
	file, _, err := Open(folder, name) // refuses what is not shared
	if err != nil {
		return nil, err
	}
	file.Close()
	if name == "." {
		return folder.OpenRoot(".")
	}
	current := folder
	for _, part := range strings.Split(name, "/") {
		next, err := Enter(current, part)
		if current != folder {
			current.Close()
		}
		if err != nil {
			return nil, err
		}
		current = next
	}
	return current, nil
}

// ArchiveReader reads an archive from its sources, one caller at a time, holding at most one folder and one file open.
type ArchiveReader struct {
	*zipfolder.Reader
	archive *Archive
	folder  *os.Root
	source  int // whose folder is open
}

// Reader reads the archive until ctx ends. A read fails with ErrChanged when a file is no longer the one laid out.
func (a *Archive) Reader(ctx context.Context) *ArchiveReader {
	r := &ArchiveReader{archive: a}
	r.Reader = a.layout.Reader(ctx, r.open)
	return r
}

func (r *ArchiveReader) open(index int) (zipfolder.File, error) {
	want := r.archive.files[index]
	file, err := r.openFile(want)
	if err != nil {
		return nil, errors.Join(ErrChanged, err)
	}
	info, err := file.Stat()
	if err != nil || info.Size() != want.size || !info.ModTime().Equal(want.modified) {
		file.Close()
		return nil, errors.Join(ErrChanged, err)
	}
	return file, nil
}

func (r *ArchiveReader) openFile(want archiveFile) (*os.File, error) {
	source := r.archive.sources[want.source]
	if source.File != nil {
		return source.File()
	}
	if r.folder == nil || r.source != want.source {
		if err := r.closeFolder(); err != nil {
			return nil, err
		}
		folder, err := source.Folder()
		if err != nil {
			return nil, err
		}
		r.folder, r.source = folder, want.source
	}
	file, _, err := Open(r.folder, cmp.Or(want.path, "."))
	return file, err
}

func (r *ArchiveReader) closeFolder() error {
	if r.folder == nil {
		return nil
	}
	err := r.folder.Close()
	r.folder = nil
	return err
}

func (r *ArchiveReader) Close() error {
	return errors.Join(r.Reader.Close(), r.closeFolder())
}
