package mobile

import (
	"encoding/json"
	"errors"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The phone's Paperboat Inbox: files received from machines, in the app's private storage (the laptop's is
// ~/Paperboat/Inbox, cli/internal/inbox/inbox.go:543-549). Kotlin opens and shares them through a FileProvider.
func (c *Core) inboxDir() string { return filepath.Join(c.dataDir, "Inbox") }

func (c *Core) inboxPath(arguments) (any, error) {
	return map[string]any{"path": c.inboxDir()}, nil
}

func (c *Core) inboxList(arguments) (any, error) {
	entries, err := os.ReadDir(c.inboxDir())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, failure("inbox", "Paperboat could not read this phone's Inbox. Restart the app.", err)
	}
	files := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !entry.Type().IsRegular() {
			continue // staging files and receipts are not received files yet
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		file := map[string]any{"id": name, "name": name, "size": info.Size(), "receivedAt": info.ModTime().UTC().Format(time.RFC3339)}
		if kind := mime.TypeByExtension(filepath.Ext(name)); kind != "" {
			file["mime"] = kind
		}
		files = append(files, file)
	}
	sort.Slice(files, func(i, j int) bool { return files[i]["receivedAt"].(string) > files[j]["receivedAt"].(string) })
	return map[string]any{"files": files, "receiving": c.receiving()}, nil
}

// inboxFile resolves an inbox id to its path, refusing anything outside the inbox.
func (c *Core) inboxFile(id string) (string, error) {
	if id == "" || id != filepath.Base(id) || strings.HasPrefix(id, ".") {
		return "", failure("not_found", "This file is no longer in the Inbox.", nil)
	}
	path := filepath.Join(c.inboxDir(), id)
	if _, err := os.Stat(path); err != nil {
		return "", failure("not_found", "This file is no longer in the Inbox.", err)
	}
	return path, nil
}

func (c *Core) inboxDelete(a arguments) (any, error) {
	path, err := c.inboxFile(a.str("id"))
	if err != nil {
		return nil, err
	}
	if err := os.Remove(path); err != nil {
		return nil, failure("inbox", "Paperboat could not delete this file. Try again.", err)
	}
	c.emit("inbox", map[string]any{})
	return nil, nil
}

// transfer is one send from the phone to a machine's Inbox.
type transfer struct {
	mu     sync.Mutex
	cancel func()
}

func (c *Core) receiving() bool { return false }

func (c *Core) cancelAllTransfers() {
	c.mu.Lock()
	transfers := c.transfers
	c.transfers = map[string]*transfer{}
	c.mu.Unlock()
	for _, t := range transfers {
		if t.cancel != nil {
			t.cancel()
		}
	}
}

func (c *Core) transferCancel(arguments) (any, error) {
	return nil, failure("unavailable", "Sending files is not ready in this build.", nil)
}

func (c *Core) transferRetry(arguments) (any, error) {
	return nil, failure("unavailable", "Sending files is not ready in this build.", nil)
}

// SendFiles sends files (detached fds from Kotlin) to a machine's Inbox.
func (c *Core) SendFiles(machineID, filesJSON string) (string, error) {
	var files []struct {
		FD int `json:"fd"`
	}
	_ = json.Unmarshal([]byte(filesJSON), &files)
	for _, f := range files {
		_ = syscall.Close(f.FD) // the fds are ours from the call on, sent or not
	}
	return "", encodeError(failure("unavailable", "Sending files is not ready in this build.", nil))
}
