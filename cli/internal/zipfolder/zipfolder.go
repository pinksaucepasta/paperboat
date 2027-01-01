// Package zipfolder lays a folder out as a zip that can be read from any offset, without packing it first: files are
// stored as they are, so every length, and the archive's size, is known from their names and sizes alone. It reads no
// file system of its own and builds for every platform, the browser's WASM included.
package zipfolder

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// ErrChanged means a file is no longer the one an Archive was laid out with.
var ErrChanged = errors.New("the folder changed while it was read")

// Entry is one file or folder of an Archive.
type Entry struct {
	Name     string // slash-separated, without the end slash
	Dir      bool
	Size     int64 // of a file
	Modified time.Time
}

// Archive is the layout of a zip: which bytes of it are which entry's. Its readers share the crc of every file they
// have read, which is all of the zip that the names and sizes do not say.
type Archive struct {
	entries   []entry
	directory int64 // where the central directory begins
	tail      []byte
	size      int64
	mu        sync.Mutex // guards every entry's crc and hashed
	// Summed, when set before the first read, is told the crc of each file that has been read whole, so that Known can
	// give it to the same archive laid out anew. It is called with mu held.
	Summed func(index int, crc uint32)
}

// Known gives the crc of the file of entries[index], read before.
func (a *Archive) Known(index int, crc uint32) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if index < len(a.entries) && !a.entries[index].Dir {
		a.entries[index].crc, a.entries[index].hashed = crc, a.entries[index].Size
	}
}

type entry struct {
	Entry
	start, record int64 // where its local header and its central record begin
	crc           uint32
	hashed        int64 // how much of the content crc covers
}

const (
	utf8Flag   = 0x800
	zip64Extra = 0x0001
	zip64Need  = 45 // the version that reads zip64
	chunkBytes = 64 << 10
)

// New lays entries out in the order given. It reads nothing.
func New(entries []Entry) (*Archive, error) {
	a := &Archive{entries: make([]entry, len(entries))}
	var offset int64
	headers := make([]*zip.FileHeader, len(entries))
	for i, e := range entries {
		if e.Dir {
			e.Size = 0
		}
		if e.Name == "" || strings.HasSuffix(e.Name, "/") || e.Size < 0 || e.Size > math.MaxInt64/2-offset {
			return nil, fmt.Errorf("pack %q: an invalid name or size", e.Name)
		}
		header, local, err := localHeader(e)
		if err != nil {
			return nil, err
		}
		headers[i] = header
		a.entries[i] = entry{Entry: e, start: offset}
		offset += int64(len(local)) + e.Size
		if !e.Dir {
			offset += int64(len(descriptor(e.Size, 0)))
		}
	}
	a.directory = offset
	zip64 := false
	for i := range a.entries {
		e := &a.entries[i]
		record, large := centralRecord(headers[i], e.Size, e.start, 0)
		e.record, zip64 = offset, zip64 || large
		offset += int64(len(record))
	}
	a.tail = endRecords(len(a.entries), a.directory, offset-a.directory, zip64)
	a.size = offset + int64(len(a.tail))
	return a, nil
}

// Size is the length of the zip.
func (a *Archive) Size() int64 { return a.size }

// localHeader is an entry's local header as archive/zip writes it for a stored entry whose crc and size follow the
// content (writer.go CreateHeader), and the header's fields, which its central record repeats.
func localHeader(e Entry) (*zip.FileHeader, []byte, error) {
	name := e.Name
	if e.Dir {
		name += "/"
	}
	header := &zip.FileHeader{Name: name, Method: zip.Store, Flags: utf8Flag, Modified: e.Modified.UTC()}
	var out bytes.Buffer
	writer := zip.NewWriter(&out) // never closed: only the header is taken from it
	_, err := writer.CreateHeader(header)
	if err == nil {
		err = writer.Flush()
	}
	if err != nil {
		return nil, nil, fmt.Errorf("pack %q: %w", e.Name, err)
	}
	return header, out.Bytes(), nil
}

// descriptor follows a file's content, with 64-bit sizes for a file over 4 GiB (writer.go writeDataDescriptor).
func descriptor(size int64, crc uint32) []byte {
	le := binary.LittleEndian
	out := le.AppendUint32(le.AppendUint32(nil, 0x08074b50), crc)
	if uint64(size) > math.MaxUint32 {
		return le.AppendUint64(le.AppendUint64(out, uint64(size)), uint64(size))
	}
	return le.AppendUint32(le.AppendUint32(out, uint32(size)), uint32(size))
}

// centralRecord is an entry's record in the central directory, and whether it needs zip64 (writer.go Close). Its length
// does not depend on crc.
func centralRecord(header *zip.FileHeader, size, start int64, crc uint32) ([]byte, bool) {
	le := binary.LittleEndian
	var large []byte
	for _, value := range []int64{size, size, start} { // uncompressed, compressed, offset
		if uint64(value) >= math.MaxUint32 {
			large = le.AppendUint64(large, uint64(value))
		}
	}
	extra, version := header.Extra, header.ReaderVersion
	if large != nil {
		extra = le.AppendUint16(le.AppendUint16(slices.Clip(extra), zip64Extra), uint16(len(large)))
		extra, version = append(extra, large...), zip64Need
	}
	out := le.AppendUint32(nil, 0x02014b50)
	//lint:ignore SA1019 the record holds the DOS date and time; CreateHeader set them from Modified
	for _, value := range []uint16{header.CreatorVersion, version, header.Flags, header.Method, header.ModifiedTime, header.ModifiedDate} {
		out = le.AppendUint16(out, value)
	}
	short := uint32(min(uint64(size), math.MaxUint32))
	for _, value := range []uint32{crc, short, short} {
		out = le.AppendUint32(out, value)
	}
	// The last three are the comment's length, the disk and the internal attributes.
	for _, value := range []uint16{uint16(len(header.Name)), uint16(len(extra)), 0, 0, 0} {
		out = le.AppendUint16(out, value)
	}
	out = le.AppendUint32(le.AppendUint32(out, 0), uint32(min(uint64(start), math.MaxUint32)))
	return append(append(out, header.Name...), extra...), large != nil
}

// endRecords closes a zip whose central directory is size bytes at start (writer.go Close).
func endRecords(records int, start, size int64, zip64 bool) []byte {
	le := binary.LittleEndian
	var out []byte
	if zip64 || records >= math.MaxUint16 || uint64(size) >= math.MaxUint32 || uint64(start) >= math.MaxUint32 {
		out = le.AppendUint64(le.AppendUint32(out, 0x06064b50), 44) // the record's length after this field
		out = le.AppendUint16(le.AppendUint16(out, zip64Need), zip64Need)
		out = le.AppendUint32(le.AppendUint32(out, 0), 0)
		for _, value := range []int64{int64(records), int64(records), size, start} {
			out = le.AppendUint64(out, uint64(value))
		}
		out = le.AppendUint32(le.AppendUint32(out, 0x07064b50), 0) // the locator
		out = le.AppendUint32(le.AppendUint64(out, uint64(start+size)), 1)
	}
	out = le.AppendUint16(le.AppendUint16(le.AppendUint32(out, 0x06054b50), 0), 0)
	count := uint16(min(records, math.MaxUint16))
	out = le.AppendUint16(le.AppendUint16(out, count), count)
	out = le.AppendUint32(out, uint32(min(uint64(size), math.MaxUint32)))
	out = le.AppendUint32(out, uint32(min(uint64(start), math.MaxUint32)))
	return le.AppendUint16(out, 0) // no comment
}

// File is the open content of one entry.
type File interface {
	io.ReaderAt
	io.Closer
}

// Reader reads an Archive, for one caller at a time, with at most one file open.
type Reader struct {
	archive *Archive
	ctx     context.Context
	open    func(index int) (File, error)
	file    File
	index   int // whose file is open
}

// Reader reads a's bytes, opening the file of entries[index] with open, which must answer ErrChanged for one that is no
// longer as it was laid out. It stops when ctx ends.
func (a *Archive) Reader(ctx context.Context, open func(index int) (File, error)) *Reader {
	return &Reader{archive: a, ctx: ctx, open: open}
}

// ReadAt reads any part of the zip. A file shorter than it was laid out is ErrChanged.
func (r *Reader) ReadAt(p []byte, offset int64) (int, error) {
	if offset < 0 {
		return 0, fs.ErrInvalid
	}
	read := 0
	for read < len(p) {
		at := offset + int64(read)
		if at >= r.archive.size {
			return read, io.EOF
		}
		if err := r.ctx.Err(); err != nil {
			return read, err
		}
		n, err := r.readPart(p[read:], at)
		read += n
		if err != nil {
			return read, err
		}
	}
	return read, nil
}

// readPart reads from the one header, content, descriptor, central record or end that at lies in.
func (r *Reader) readPart(p []byte, at int64) (int, error) {
	a := r.archive
	if tail := a.size - int64(len(a.tail)); at >= tail {
		return copy(p, a.tail[at-tail:]), nil
	}
	central := at >= a.directory
	index := sort.Search(len(a.entries), func(i int) bool {
		if central {
			return a.entries[i].record > at
		}
		return a.entries[i].start > at
	}) - 1
	e := &a.entries[index]
	header, local, err := localHeader(e.Entry)
	if err != nil {
		return 0, err
	}
	if central {
		crc, err := r.sum(index)
		if err != nil {
			return 0, err
		}
		record, _ := centralRecord(header, e.Size, e.start, crc)
		return copy(p, record[at-e.record:]), nil
	}
	at -= e.start
	if at < int64(len(local)) {
		return copy(p, local[at:]), nil
	}
	at -= int64(len(local))
	if at < e.Size {
		return r.readFile(p[:min(int64(len(p)), e.Size-at)], index, at)
	}
	crc, err := r.sum(index)
	if err != nil {
		return 0, err
	}
	return copy(p, descriptor(e.Size, crc)[at-e.Size:]), nil
}

// readFile fills p from the content of an entry.
func (r *Reader) readFile(p []byte, index int, at int64) (int, error) {
	if r.file == nil || r.index != index {
		if err := r.Close(); err != nil {
			return 0, err
		}
		file, err := r.open(index)
		if err != nil {
			return 0, err
		}
		r.file, r.index = file, index
	}
	n, err := r.file.ReadAt(p, at)
	if n < len(p) {
		if err == nil || err == io.EOF {
			err = ErrChanged
		}
		return n, err
	}
	r.archive.hash(index, p, at)
	return n, nil
}

// hash extends an entry's crc with data, read at offset at, if it continues what the crc already covers.
func (a *Archive) hash(index int, data []byte, at int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := &a.entries[index]
	if end := at + int64(len(data)); at <= e.hashed && e.hashed < end {
		e.crc = crc32.Update(e.crc, crc32.IEEETable, data[e.hashed-at:])
		e.hashed = end
		if end == e.Size && a.Summed != nil {
			a.Summed(index, e.crc)
		}
	}
}

// sum is an entry's crc. What no reader has read of its file is read now, in chunks, without holding the lock.
// An archive laid out anew reads files again for their crc, but for those it is told (Known).
func (r *Reader) sum(index int) (uint32, error) {
	a := r.archive
	size := a.entries[index].Size
	var chunk []byte
	for {
		a.mu.Lock()
		crc, hashed := a.entries[index].crc, a.entries[index].hashed
		a.mu.Unlock()
		if hashed == size {
			return crc, nil
		}
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
		if chunk == nil {
			chunk = make([]byte, min(size-hashed, chunkBytes))
		}
		if _, err := r.readFile(chunk[:min(size-hashed, int64(len(chunk)))], index, hashed); err != nil {
			return 0, err
		}
	}
}

// Close closes the file that is open.
func (r *Reader) Close() error {
	if r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil
	return err
}
