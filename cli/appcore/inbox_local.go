//go:build linux

package appcore

import (
	"cmp"
	"errors"
	"io/fs"
	"mime"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/sharedfolder"
)

// This phone's Inbox as the app reads it: the received files and folders still in the app. The app takes an id as it is:
// a received item's is its name, that of something inside a received folder its slash path inside the Inbox. Everything
// is reached from the Inbox folder one element at a time: never a link, never anything outside, and never one of
// Paperboat's own names in the top folder (inbox.OwnedFileName: partial downloads, unfinished folders, notes). Every
// other name is listed, hidden or not.

// inboxFolderItems is the most items inbox.folder lists.
const inboxFolderItems = 1000

func (c *Core) inboxList(arguments) (any, error) {
	files, err := c.inboxLevel(".", -1)
	if errors.Is(err, fs.ErrNotExist) {
		files, err = []map[string]any{}, nil // nothing received yet
	}
	if err != nil {
		return nil, failure("inbox", "Paperboat could not read this phone's Inbox. Restart the app.", err)
	}
	slices.SortStableFunc(files, func(a, b map[string]any) int {
		return strings.Compare(b["receivedAt"].(string), a["receivedAt"].(string))
	})
	out := map[string]any{"files": files, "receiving": c.receiving()}
	c.mu.Lock()
	if c.receiveFailure != "" {
		out["error"] = c.receiveFailure
	}
	c.mu.Unlock()
	return out, nil
}

// inboxFolder lists one level of a received folder: folders first, then by name.
func (c *Core) inboxFolder(a arguments) (any, error) {
	id := a.str("id")
	if id == "." {
		id = "" // the Inbox is not one of its folders
	}
	files, err := c.inboxLevel(id, inbox.ScanLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, failure("not_found", "This folder is no longer in the Inbox.", err)
	}
	if err != nil {
		return nil, failure("inbox", "Paperboat could not read this folder. Try again.", err)
	}
	slices.SortFunc(files, func(a, b map[string]any) int {
		aFolder, bFolder := a["isFolder"] == true, b["isFolder"] == true
		if aFolder != bFolder {
			if aFolder {
				return -1
			}
			return 1
		}
		return cmp.Compare(a["name"].(string), b["name"].(string))
	})
	return map[string]any{"files": files[:min(len(files), inboxFolderItems)]}, nil
}

// inboxLevel describes what the folder id holds, "." being the Inbox itself; at most limit entries are read, all when it
// is -1. fs.ErrNotExist: there is no such folder.
func (c *Core) inboxLevel(id string, limit int) ([]map[string]any, error) {
	if !fs.ValidPath(id) || id != "." && ownedInboxID(id) {
		return nil, fs.ErrNotExist
	}
	top, err := os.OpenRoot(c.inboxDir())
	if err != nil {
		return nil, err
	}
	defer top.Close()
	folder, info, err := sharedfolder.Open(top, id)
	if err != nil {
		return nil, err
	}
	defer folder.Close()
	if !info.IsDir() {
		return nil, fs.ErrNotExist
	}
	entries, err := sharedfolder.List(folder, limit)
	if err != nil {
		return nil, err
	}
	files := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		if item := path.Join(id, entry.Name()); !ownedInboxID(item) {
			files = append(files, inboxEntry(top, item, entry))
		}
	}
	return files, nil
}

// ownedInboxID reports that id is, or lies inside, one of Paperboat's own items of the Inbox's top folder.
func ownedInboxID(id string) bool {
	first, _, _ := strings.Cut(id, "/")
	return inbox.OwnedFileName(first)
}

func inboxEntry(top *os.Root, id string, info fs.FileInfo) map[string]any {
	file := map[string]any{"id": id, "name": info.Name(), "size": info.Size(), "receivedAt": info.ModTime().UTC().Format(time.RFC3339)}
	if info.IsDir() {
		file["size"], file["isFolder"], file["items"] = 0, true, inboxItems(top, id)
	} else if kind := mime.TypeByExtension(filepath.Ext(info.Name())); kind != "" {
		file["mime"] = kind
	}
	return file
}

// inboxItems counts what a folder holds, at most inbox.CountLimit; one that cannot be read counts none.
func inboxItems(top *os.Root, id string) int {
	folder, _, err := sharedfolder.Open(top, id)
	if err != nil {
		return 0
	}
	defer folder.Close()
	entries, _ := sharedfolder.List(folder, inbox.CountLimit)
	return len(entries)
}

// inboxFile finds the file or folder id names. It returns the folder that holds the item, in which it goes by
// info.Name(); the caller closes it.
func (c *Core) inboxFile(id string) (*os.Root, fs.FileInfo, error) {
	gone := func(cause error) error { return failure("not_found", "This file is no longer in the Inbox.", cause) }
	if id == "." || !fs.ValidPath(id) || ownedInboxID(id) {
		return nil, nil, gone(nil)
	}
	parent, err := os.OpenRoot(c.inboxDir())
	if err != nil {
		return nil, nil, gone(err)
	}
	parts := strings.Split(id, "/")
	last := len(parts) - 1
	for _, name := range parts[:last] {
		next, err := enterInboxFolder(parent, name)
		parent.Close()
		if err != nil {
			return nil, nil, gone(err)
		}
		parent = next
	}
	info, err := parent.Lstat(parts[last])
	if err != nil || !sharedfolder.Visible(info) {
		parent.Close()
		return nil, nil, gone(err)
	}
	return parent, info, nil
}

func enterInboxFolder(parent *os.Root, name string) (*os.Root, error) {
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !sharedfolder.Visible(info) {
		return nil, fs.ErrNotExist
	}
	return sharedfolder.Enter(parent, name)
}

// inboxDelete deletes a file, or a folder with everything in it; links inside go, never what they point to.
func (c *Core) inboxDelete(a arguments) (any, error) {
	parent, info, err := c.inboxFile(a.str("id"))
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	remove := parent.Remove
	if info.IsDir() {
		remove = parent.RemoveAll
	}
	if err := remove(info.Name()); err != nil {
		return nil, failure("inbox", "Paperboat could not delete this file. Try again.", err)
	}
	c.emit("inbox", map[string]any{})
	return nil, nil
}
