package inbox

// What is inside delivered folders has ids too. An id says nothing about where its item is, so the paths of the ids
// that were handed out are kept: the listed ones in memory, the ones in share links also in a file. A kept path is
// only a hint; reach checks it again every time.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/filelock"
	"github.com/pinksaucepasta/paperboat/cli/internal/sharedfolder"
	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
)

const (
	// linksName and linksLockName are Paperboat's own files in the Inbox folder, beside the receipt journal.
	linksName     = ".paperboat-links.json"
	linksLockName = ".paperboat-links.lock"
	// pinLifetime is the longest a share link lives (24 hours) and an hour more.
	pinLifetime = 25 * time.Hour
	// pinFresh is how old a pin may be and still outlive a link made now: asking again does not write the file again.
	pinFresh = 30 * time.Minute
	pinLimit = 10_000
	// linksReadLimit holds pinLimit paths of the longest length, every byte escaped.
	linksReadLimit = 64 << 20
	linksLockWait  = 30 * time.Second
	// listedLimit bounds the listed ids in memory. They are kept in two halves, and the older half goes whole.
	listedLimit = 50_000
	// countedFolders is how many folders of one level have their items counted, so a level of many folders stays cheap.
	countedFolders = 200
)

type rootID struct{ root, id string }

var listed struct {
	sync.Mutex
	newer, older map[rootID]string
}

type pin struct {
	Path string    `json:"path"`
	At   time.Time `json:"at"`
}

type pinFile struct {
	Pins map[string]pin `json:"pins"` // by id
}

var pinned struct {
	sync.Mutex // also serialises this process's writes of the file
	roots      map[string]map[string]pin
}

// ListFolder lists one level of the folder id, at any depth: folders first, then by name; at most limit entries, and
// how many there are (at most ScanLimit are read). leftOut: the level also holds links, which are never listed. The
// listed entries' ids are remembered, so they can be opened, sized and removed. The first countedFolders folders have
// their Items.
func ListFolder(root, id string, limit int) (files []File, total int, leftOut bool, err error) {
	folder, entry, err := OpenFolder(root, id)
	if err != nil {
		return nil, 0, false, err
	}
	defer folder.Close()
	all, leftOut, err := level(folder, ".")
	if err != nil {
		return nil, 0, false, err
	}
	key, err := idKeyOf(root)
	if err != nil {
		return nil, 0, false, err
	}
	files = make([]File, 0, len(all))
	for _, file := range all {
		file.Path = entry.Path + "/" + file.Name
		file.ID = key.id(file.Path)
		if !nestedPath(file.Path) {
			continue // too deep, or a name this system cannot open by path
		}
		files = append(files, file)
	}
	total = len(files)
	files = files[:min(total, limit)]
	for i := range files[:min(len(files), countedFolders)] {
		if files[i].Folder { // folders come first
			files[i].Items = countItems(folder, files[i].Name)
		}
	}
	remember(root, files)
	return files, total, leftOut, nil
}

// Pin keeps where the item id is, so a share link to it works after a restart. A delivered file or folder needs none.
func Pin(root, id string) error {
	parent, file, err := find(root, id)
	if err != nil {
		return err
	}
	if err := parent.Close(); err != nil || file.Path == file.Name {
		return err
	}
	pinned.Lock()
	defer pinned.Unlock()
	if kept := pinned.roots[root][id]; kept.Path == file.Path && time.Since(kept.At) < pinFresh {
		return nil
	}
	return writePin(root, id, file.Path)
}

// writePin adds one pin to the file. The caller holds pinned's lock; the file lock is against another process.
func writePin(root, id, path string) (err error) {
	folder := linkTarget(root)
	ctx, cancel := context.WithTimeout(context.Background(), linksLockWait)
	defer cancel()
	unlock, err := filelock.Lock(ctx, filepath.Join(folder, linksLockName))
	if err != nil {
		return fmt.Errorf("lock the Inbox's share link paths: %w", err)
	}
	defer func() { err = errors.Join(err, unlock()) }()
	pins, err := readPins(folder)
	if err != nil {
		return fmt.Errorf("read the Inbox's share link paths: %w", err)
	}
	pins[id] = pin{Path: path, At: time.Now().UTC()}
	boundPins(pins)
	body, err := json.Marshal(pinFile{Pins: pins})
	if err == nil {
		err = atomicfile.Write(filepath.Join(folder, linksName), body, atomicfile.CurrentOwnerOptions(0o600))
	}
	if err != nil {
		return fmt.Errorf("save the Inbox's share link paths: %w", err)
	}
	keepPins(root, pins)
	return nil
}

// readPins reads the pins that still count. A file that is missing, damaged or not a plain file holds none, and the
// next Pin makes it anew.
func readPins(root string) (map[string]pin, error) {
	none := map[string]pin{}
	inbox, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer inbox.Close()
	handle, info, err := sharedfolder.OpenEntry(inbox, linksName)
	if errors.Is(err, fs.ErrNotExist) {
		return none, nil
	}
	if err != nil {
		return nil, err
	}
	defer handle.Close()
	if info.IsDir() {
		return none, nil
	}
	data, err := io.ReadAll(io.LimitReader(handle, linksReadLimit+1))
	if err != nil {
		return nil, err
	}
	var file pinFile
	if len(data) > linksReadLimit || json.Unmarshal(data, &file) != nil || file.Pins == nil {
		return none, nil
	}
	maps.DeleteFunc(file.Pins, func(_ string, kept pin) bool { return time.Since(kept.At) > pinLifetime })
	return file.Pins, nil
}

// boundPins drops the oldest pins above pinLimit.
func boundPins(pins map[string]pin) {
	if len(pins) <= pinLimit {
		return
	}
	ids := slices.SortedFunc(maps.Keys(pins), func(a, b string) int {
		return cmp.Or(pins[a].At.Compare(pins[b].At), strings.Compare(a, b))
	})
	for _, id := range ids[:len(ids)-pinLimit] {
		delete(pins, id)
	}
}

// keepPins is called with pinned's lock held.
func keepPins(root string, pins map[string]pin) {
	if pinned.roots == nil {
		pinned.roots = map[string]map[string]pin{}
	}
	pinned.roots[root] = pins
}

// recall is the path remembered for id, "" when there is none. The pins file is read once for each Inbox folder.
func recall(root, id string) string {
	listed.Lock()
	path, ok := listed.newer[rootID{root, id}]
	if !ok {
		path, ok = listed.older[rootID{root, id}]
	}
	listed.Unlock()
	if ok {
		return path
	}
	pinned.Lock()
	defer pinned.Unlock()
	pins, loaded := pinned.roots[root]
	if !loaded {
		var err error
		if pins, err = readPins(root); err != nil {
			return "" // not remembered as read: the next call tries again
		}
		keepPins(root, pins)
	}
	return pins[id].Path
}

func remember(root string, files []File) {
	listed.Lock()
	defer listed.Unlock()
	for _, file := range files {
		if listed.newer == nil || len(listed.newer) >= listedLimit/2 {
			listed.older, listed.newer = listed.newer, map[rootID]string{}
		}
		listed.newer[rootID{root, file.ID}] = file.Path
	}
}

// forget drops the listed ids of path and of everything under it.
func forget(root, path string) {
	gone := func(key rootID, kept string) bool {
		return key.root == root && (kept == path || strings.HasPrefix(kept, path+"/"))
	}
	listed.Lock()
	defer listed.Unlock()
	maps.DeleteFunc(listed.newer, gone)
	maps.DeleteFunc(listed.older, gone)
}

// nestedPath reports the shape of a path to something inside a delivered folder. Localize refuses what Windows reads
// as something else than a name: a drive, a stream, a device, a backslash.
func nestedPath(path string) bool {
	_, err := filepath.Localize(path)
	return err == nil && len(path) <= transfername.MaxFolderPathBytes && strings.Contains(path, "/")
}

// reach opens the folder that holds the item at path, from the Inbox folder, one element at a time. Every element has
// to be shared, no link is followed, and the path has to have the id. The inbox stays open; the caller closes both.
func reach(inbox *os.Root, id, path string) (*os.Root, File, error) {
	elements := strings.Split(path, "/")
	if !nestedPath(path) || !deliveredName(elements[0]) {
		return nil, File{}, ErrFileNotFound
	}
	if is, err := FileID(inbox.Name(), path); err != nil {
		return nil, File{}, err
	} else if is != id {
		return nil, File{}, ErrFileNotFound
	}
	last := len(elements) - 1
	parent := inbox
	for _, name := range elements[:last] {
		next, err := enterShared(parent, name)
		if parent != inbox {
			parent.Close()
		}
		if err != nil {
			return nil, File{}, ErrFileNotFound
		}
		parent = next
	}
	info, err := parent.Lstat(elements[last])
	if err != nil || !sharedfolder.Visible(info) {
		parent.Close() // never the inbox: a nested path has a folder before the item
		return nil, File{}, ErrFileNotFound
	}
	file := fileOf(info)
	file.ID, file.Path = id, path
	return parent, file, nil
}

func enterShared(parent *os.Root, name string) (*os.Root, error) {
	info, err := parent.Lstat(name)
	if err != nil || !sharedfolder.Visible(info) {
		return nil, ErrFileNotFound
	}
	return sharedfolder.Enter(parent, name)
}
