package transfername

import (
	"archive/tar"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// FolderEntry is a file or folder inside a folder that a browser or a phone hands over, which have no path to walk.
type FolderEntry struct {
	Path string // slash-separated, relative to the folder; every folder on the way is an entry of its own
	Dir  bool
	Size int64
}

// FolderLayout is how a folder is sent: Order holds the entries' positions in sending order, Sent the name each goes under.
type FolderLayout struct {
	Name  string
	Order []int
	Sent  []string
}

// LayoutFolder orders and names a folder's entries as pb send does (folders before what is in them, names sorted, each made
// storable on the receiver's platform), and refuses with a sentence for the person what that machine cannot store.
func LayoutFolder(platform, name string, entries []FolderEntry) (FolderLayout, error) {
	if len(entries) > MaxFolderEntries {
		return FolderLayout{}, fmt.Errorf("%s holds more than %d files and folders, more than one send carries. Send part of it, or a zip of it. Nothing was sent.", name, MaxFolderEntries)
	}
	layout := FolderLayout{Name: Receivable(platform, name), Order: make([]int, len(entries)), Sent: make([]string, len(entries))}
	keys := make([]string, len(entries))
	for i, entry := range entries {
		layout.Order[i] = i
		keys[i] = strings.ReplaceAll(entry.Path, "/", "\x00") // so "a/b" sorts before "a-b", as walking the folder does
	}
	slices.SortFunc(layout.Order, func(a, b int) int { return strings.Compare(keys[a], keys[b]) })
	var reasons []string
	refuse := func(path, reason string) { reasons = append(reasons, fmt.Sprintf("%q: %s", path, reason)) }
	if reason := Refusal(platform, layout.Name); reason != "" {
		refuse(name, reason)
	}
	seen := make(map[string]bool, len(entries))
	for i, at := range layout.Order {
		parts := strings.Split(entries[at].Path, "/")
		for j := range parts {
			parts[j] = Receivable(platform, parts[j])
		}
		sent := strings.Join(parts, "/")
		layout.Sent[i] = sent
		if reason := FolderPathRefusal(platform, sent); reason != "" {
			refuse(name+"/"+entries[at].Path, reason)
		} else if seen[sent] {
			refuse(name+"/"+sent, "two entries would arrive under this name")
		}
		seen[sent] = true
	}
	if len(reasons) == 0 {
		if reason := FolderCollision(platform, layout.Sent); reason != "" {
			reasons = append(reasons, reason)
		}
	}
	if len(reasons) == 0 {
		return layout, nil
	}
	if more := len(reasons) - 5; more > 0 {
		reasons = append(reasons[:5], fmt.Sprintf("and %d more", more))
	}
	return FolderLayout{}, errors.New("Nothing was sent, because the machine cannot store " + strings.Join(reasons, "; ") + ". Rename it and send again.")
}

// folderModTime is fixed: the receiver does not keep modification times (a single file does not either), and a fixed
// value keeps the stream identical from one pass to the next.
var folderModTime = time.Unix(0, 0)

// FolderHeader is the tar header of one entry of a sent folder.
func FolderHeader(path string, dir bool, size int64) *tar.Header {
	if dir {
		return &tar.Header{Name: path + "/", ModTime: folderModTime, Typeflag: tar.TypeDir, Mode: 0o755}
	}
	return &tar.Header{Name: path, ModTime: folderModTime, Typeflag: tar.TypeReg, Mode: 0o644, Size: size}
}
