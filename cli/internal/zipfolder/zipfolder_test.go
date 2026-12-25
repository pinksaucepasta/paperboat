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
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"
)

type memory struct{ io.ReaderAt }

func (memory) Close() error { return nil }

func opener(contents [][]byte) func(int) (File, error) {
	return func(index int) (File, error) { return memory{bytes.NewReader(contents[index])}, nil }
}

func fixture() ([]Entry, [][]byte) {
	entries := []Entry{
		{Name: "Holiday photos", Dir: true},
		{Name: "Holiday photos/empty", Dir: true},
		{Name: "Holiday photos/empty.txt"},
		{Name: "Holiday photos/ünï 日本.txt"},
		{Name: "Holiday photos/big.bin"},
		{Name: "note.txt"},
	}
	contents := [][]byte{nil, nil, {}, []byte("héllo"), bytes.Repeat([]byte("0123456789abcdef"), 9000), []byte("note")}
	for i := range entries {
		entries[i].Size = int64(len(contents[i]))
		entries[i].Modified = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC).Add(time.Duration(i) * time.Hour)
	}
	return entries, contents
}

func layout(t *testing.T, entries []Entry) *Archive {
	t.Helper()
	archive, err := New(entries)
	if err != nil {
		t.Fatal(err)
	}
	return archive
}

func whole(t *testing.T, archive *Archive, contents [][]byte) []byte {
	t.Helper()
	reader := archive.Reader(context.Background(), opener(contents))
	defer reader.Close()
	out, err := io.ReadAll(io.NewSectionReader(reader, 0, archive.Size()))
	if err != nil || int64(len(out)) != archive.Size() {
		t.Fatalf("read %d of %d bytes: %v", len(out), archive.Size(), err)
	}
	return out
}

func TestArchiveReadsAsAZip(t *testing.T) {
	entries, contents := fixture()
	archive := layout(t, entries)
	out := whole(t, archive, contents)
	read, err := zip.NewReader(bytes.NewReader(out), int64(len(out)))
	if err != nil || len(read.File) != len(entries) {
		t.Fatalf("zip: %v", err)
	}
	for i, file := range read.File {
		name := entries[i].Name
		if entries[i].Dir {
			name += "/"
		}
		if file.Name != name || file.Method != zip.Store || !file.Modified.Equal(entries[i].Modified) || file.CRC32 != crc32.ChecksumIEEE(contents[i]) {
			t.Errorf("entry %d: %q %d %v %x", i, file.Name, file.Method, file.Modified, file.CRC32)
		}
		content, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(content) // checks the crc against the descriptor and the directory
		if err != nil || !bytes.Equal(body, contents[i]) {
			t.Errorf("%s: %d bytes, %v", file.Name, len(body), err)
		}
		content.Close()
	}
}

// Ranges in any order, by several readers at once, give the bytes one sequential read gives: the crc of a file that no
// reader has read yet is read when it is asked for.
func TestArchiveReadInAnyOrderIsTheSame(t *testing.T) {
	entries, contents := fixture()
	want := whole(t, layout(t, entries), contents)
	archive := layout(t, entries)
	var readers sync.WaitGroup
	for seed := range 4 {
		var starts []int
		random := rand.New(rand.NewPCG(uint64(seed), 1))
		for at := 0; at < len(want); at += 1 + random.IntN(4000) {
			starts = append(starts, at)
		}
		readers.Add(1)
		go func() {
			defer readers.Done()
			reader := archive.Reader(context.Background(), opener(contents))
			defer reader.Close()
			for _, i := range random.Perm(len(starts)) {
				end := len(want)
				if i+1 < len(starts) {
					end = starts[i+1]
				}
				part := make([]byte, end-starts[i])
				if n, err := reader.ReadAt(part, int64(starts[i])); n != len(part) || err != nil || !bytes.Equal(part, want[starts[i]:end]) {
					t.Errorf("ReadAt(%d, %d) = %d, %v", len(part), starts[i], n, err)
					return
				}
			}
		}()
	}
	readers.Wait()
}

type counted struct {
	memory
	read func()
}

func (c counted) ReadAt(p []byte, at int64) (int, error) {
	c.read()
	return c.memory.ReadAt(p, at)
}

func TestArchiveStopsReadingForACRCWhenTheCallerIsGone(t *testing.T) {
	content := make([]byte, 5*chunkBytes)
	archive := layout(t, []Entry{{Name: "big", Size: int64(len(content))}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reads := 0
	reader := archive.Reader(ctx, func(int) (File, error) {
		return counted{memory{bytes.NewReader(content)}, func() { reads++; cancel() }}, nil
	})
	defer reader.Close()
	_, err := reader.ReadAt(make([]byte, archive.Size()-archive.directory), archive.directory)
	if !errors.Is(err, context.Canceled) || reads != 1 {
		t.Fatalf("%d reads, %v", reads, err)
	}
}

func TestArchiveShortFileIsChanged(t *testing.T) {
	archive := layout(t, []Entry{{Name: "a", Size: 10}})
	reader := archive.Reader(context.Background(), opener([][]byte{[]byte("short")}))
	defer reader.Close()
	for _, offset := range []int64{0, archive.directory} {
		if _, err := io.ReadAll(io.NewSectionReader(reader, offset, archive.Size()-offset)); !errors.Is(err, ErrChanged) {
			t.Errorf("from %d: %v", offset, err)
		}
	}
}

type zeros struct{}

func (zeros) ReadAt(p []byte, _ int64) (int, error) {
	clear(p)
	return len(p), nil
}

// A file over 4 GiB and what lies behind it need zip64; its content and crc are made up, so nothing that large is read.
func TestArchiveOfAHugeFile(t *testing.T) {
	const huge = int64(5) << 30
	archive := layout(t, []Entry{{Name: "huge.bin", Size: huge}, {Name: "after.txt", Size: 5}, {Name: "folder", Dir: true}})
	archive.entries[0].crc, archive.entries[0].hashed = 0x12345678, huge
	reader := archive.Reader(context.Background(), func(index int) (File, error) {
		if index == 0 {
			return memory{zeros{}}, nil
		}
		return memory{strings.NewReader("after")}, nil
	})
	defer reader.Close()
	read, err := zip.NewReader(reader, archive.Size())
	if err != nil || len(read.File) != 3 {
		t.Fatalf("zip: %v", err)
	}
	if file := read.File[0]; file.UncompressedSize64 != uint64(huge) || file.CompressedSize64 != uint64(huge) || file.CRC32 != 0x12345678 {
		t.Fatalf("huge: %+v", file.FileHeader)
	}
	content, err := read.File[1].Open()
	if err != nil {
		t.Fatal(err)
	}
	if body, err := io.ReadAll(content); err != nil || string(body) != "after" {
		t.Fatalf("behind 4 GiB: %q, %v", body, err)
	}
	data, err := read.File[0].DataOffset()
	if err != nil {
		t.Fatal(err)
	}
	descriptor := make([]byte, 24)
	if _, err := reader.ReadAt(descriptor, data+huge); err != nil || binary.LittleEndian.Uint64(descriptor[8:]) != uint64(huge) || binary.LittleEndian.Uint32(descriptor[4:]) != 0x12345678 {
		t.Fatalf("descriptor %x, %v", descriptor, err)
	}
}

func TestArchiveOfMoreFilesThanAShortCounts(t *testing.T) {
	entries := make([]Entry, 70_000)
	for i := range entries {
		entries[i] = Entry{Name: fmt.Sprintf("many/%05d", i)}
	}
	archive := layout(t, entries)
	reader := archive.Reader(context.Background(), opener(make([][]byte, len(entries))))
	defer reader.Close()
	read, err := zip.NewReader(reader, archive.Size())
	if err != nil || len(read.File) != len(entries) || read.File[len(entries)-1].Name != "many/69999" {
		t.Fatalf("zip: %v", err)
	}
}
