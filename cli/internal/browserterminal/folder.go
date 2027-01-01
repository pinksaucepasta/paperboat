package browserterminal

import (
	"archive/tar"
	"bytes"
	"encoding/json"

	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
)

// folderPacking is what the page asks for: a folder's entries, and the platform of the machine it goes to ("": not chosen yet).
type folderPacking struct {
	Platform string   `json:"platform"`
	Name     string   `json:"name"`
	Paths    []string `json:"paths"`
	Sizes    []int64  `json:"sizes"` // -1 for a folder
}

// packedFolder tells the page how to join its files into the tar pb send makes: for each entry in Order the header's bytes
// (Headers holds their lengths), the file, and zeros up to the next 512 bytes; 1024 zeros end it. The files stay on disk.
type packedFolder struct {
	Name    string `json:"name"`
	Renamed bool   `json:"renamed"`
	Order   []int  `json:"order"`
	Headers []int  `json:"headers"`
}

// packFolder returns the answer as JSON and all headers one after another. pause runs now and then, so a large folder does
// not hold up the terminals that share this thread.
func packFolder(request []byte, pause func()) (answer, headers []byte, err error) {
	var asked folderPacking
	if err := json.Unmarshal(request, &asked); err != nil {
		return nil, nil, err
	}
	entries := make([]transfername.FolderEntry, min(len(asked.Paths), len(asked.Sizes)))
	for i := range entries {
		entries[i] = transfername.FolderEntry{Path: asked.Paths[i], Dir: asked.Sizes[i] < 0, Size: max(asked.Sizes[i], 0)}
	}
	layout, err := transfername.LayoutFolder(asked.Platform, asked.Name, entries)
	if err != nil {
		return nil, nil, err
	}
	packed := packedFolder{Name: layout.Name, Renamed: layout.Name != asked.Name, Order: layout.Order, Headers: make([]int, len(entries))}
	var out bytes.Buffer
	for i, at := range layout.Order {
		if i%1000 == 999 {
			pause()
		}
		before := out.Len()
		packed.Renamed = packed.Renamed || layout.Sent[i] != entries[at].Path
		if err := tar.NewWriter(&out).WriteHeader(transfername.FolderHeader(layout.Sent[i], entries[at].Dir, entries[at].Size)); err != nil {
			return nil, nil, err
		}
		packed.Headers[i] = out.Len() - before
	}
	answer, err = json.Marshal(packed)
	return answer, out.Bytes(), err
}
