package filetransfer

import (
	"fmt"
	"io"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
)

// PickedFolder is a folder source of entries a person picked on a system that gives apps no paths (Android): the same tar
// as Prepare makes of a folder on disk. open opens the file at an entry's path, each time the stream reaches it.
func PickedFolder(platform, name string, entries []transfername.FolderEntry, open func(path string) (*os.File, error), maxBytes int64) (Source, error) {
	layout, err := transfername.LayoutFolder(platform, name, entries)
	if err != nil {
		return Source{}, err
	}
	stream, folder := &folderStream{open: open, entries: make([]folderEntry, len(entries))}, &Folder{}
	for i, at := range layout.Order {
		entry := entries[at]
		stream.entries[i] = folderEntry{rel: entry.Path, sent: layout.Sent[i], dir: entry.Dir, size: entry.Size}
		folder.add(entry.Path, layout.Sent[i])
		if !entry.Dir {
			folder.Files++
		}
	}
	source, err := folderSource(layout.Name, stream, folder, Limits{MaxFileBytes: maxBytes})
	if err != nil {
		return Source{}, err
	}
	source.OriginalName = renamedFrom(name, layout.Name)
	return source, nil
}

func copyPickedFile(w io.Writer, entry folderEntry, open func(string) (*os.File, error)) error {
	file, err := open(entry.rel)
	if err != nil {
		return fmt.Errorf("open %s: %w", entry.rel, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != entry.size {
		return &SourceChangedError{Path: entry.rel}
	}
	if _, err := io.CopyN(w, file, entry.size); err != nil {
		return fmt.Errorf("read %s: %w", entry.rel, err)
	}
	return nil
}
