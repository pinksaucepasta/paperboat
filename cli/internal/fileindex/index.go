package fileindex

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

const cacheVersion = 1

var activeRefreshes sync.Map

type refreshCall struct {
	done       chan struct{}
	files      []string
	err        error
	background bool
}

type refreshFailure struct{ err error }

func (e refreshFailure) Error() string { return "file index refresh failed" }
func (e refreshFailure) Unwrap() error { return e.err }

type directory struct {
	ModTime  int64    `json:"mod_time"`
	Files    []string `json:"files,omitempty"`
	Children []string `json:"children,omitempty"`
}

type cache struct {
	Version     int                  `json:"version"`
	Root        string               `json:"root"`
	Directories map[string]directory `json:"directories"`
}

func CachePath() (string, error) {
	return filepath.Join(statedir.CacheDir(), "file-index.json"), nil
}

func Load(root, cachePath string) ([]string, bool) {
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, false
	}
	value, ok := loadCache(cachePath, absoluteRoot)
	if !ok {
		return nil, false
	}
	files := make([]string, 0, 4096)
	for _, record := range value.Directories {
		files = append(files, record.Files...)
	}
	sort.Strings(files)
	return files, true
}

func RefreshInBackground(ctx context.Context, root, cachePath string) {
	_ = startRefresh(ctx, root, cachePath, true)
}

func RefreshReady(cachePath string) bool {
	value, ok := activeRefreshes.Load(cachePath)
	if !ok {
		return false
	}
	select {
	case <-value.(*refreshCall).done:
		return true
	default:
		return false
	}
}

// Current waits for the refresh started by the home screen, or starts one
// when this process has not warmed the index yet.
func Current(ctx context.Context, root, cachePath string) ([]string, error) {
	call := startRefresh(ctx, root, cachePath, false)
	select {
	case <-call.done:
		activeRefreshes.CompareAndDelete(cachePath, call)
		return call.files, call.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func startRefresh(ctx context.Context, root, cachePath string, background bool) *refreshCall {
	call := &refreshCall{done: make(chan struct{}), background: background}
	actual, loaded := activeRefreshes.LoadOrStore(cachePath, call)
	if loaded {
		return actual.(*refreshCall)
	}
	go func() {
		defer close(call.done)
		if ctx == nil {
			ctx = context.Background()
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		call.files, call.err = Refresh(ctx, root, cachePath)
		if call.background && call.err != nil {
			errorreport.Current().ObserveFailure(ctx, "paperboat-cli", "send", "command", "command_failed", call.err)
		}
	}()
	return call
}

// Refresh returns regular, non-hidden files and persists directory metadata so
// later refreshes only reread directories whose immediate contents changed.
func Refresh(ctx context.Context, root, cachePath string) ([]string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, refreshFailure{err: err}
	}
	previous := readCache(cachePath, root)
	next := cache{Version: cacheVersion, Root: root, Directories: make(map[string]directory, len(previous.Directories))}
	queue := []string{root}
	files := make([]string, 0, 4096)
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		dir := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		info, statErr := os.Stat(dir)
		if statErr != nil || !info.IsDir() {
			continue
		}
		record, unchanged := previous.Directories[dir]
		if !unchanged || record.ModTime != info.ModTime().UnixNano() {
			var readOK bool
			record, readOK = readDirectory(root, dir, info.ModTime().UnixNano())
			if !readOK {
				continue
			}
		}
		next.Directories[dir] = record
		files = append(files, record.Files...)
		queue = append(queue, record.Children...)
	}
	sort.Strings(files)
	if err := writeCache(cachePath, next); err != nil {
		return nil, refreshFailure{err: err}
	}
	return files, nil
}

func readDirectory(root, dir string, modTime int64) (directory, bool) {
	record := directory{ModTime: modTime}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return record, false
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || (entry.IsDir() && skipDirectory(runtime.GOOS, root, dir, name)) {
			continue
		}
		path := filepath.Join(dir, name)
		if entry.IsDir() {
			record.Children = append(record.Children, path)
			continue
		}
		info, infoErr := entry.Info()
		if infoErr == nil && info.Mode().IsRegular() {
			record.Files = append(record.Files, path)
		}
	}
	return record, true
}

func skipDirectory(goos, root, parent, name string) bool {
	if name == "node_modules" || name == "vendor" {
		return true
	}
	// Windows user profiles contain a large, frequently changing AppData tree
	// (and compatibility junctions such as Application Data/Local Settings).
	// It is application state rather than user files, and recursively walking it
	// makes the first Send Files picker take tens of seconds. Keep the index
	// focused on files a user would normally send while retaining similarly named
	// directories nested inside the workspace.
	if goos == "windows" && parent == root {
		switch strings.ToLower(name) {
		case "appdata", "application data", "local settings":
			return true
		}
	}
	if goos != "darwin" {
		return false
	}
	return parent == root && name == "Library" || strings.HasSuffix(strings.ToLower(name), ".app")
}

func readCache(path, root string) cache {
	value, ok := loadCache(path, root)
	if !ok {
		return cache{Version: cacheVersion, Root: root, Directories: map[string]directory{}}
	}
	return value
}

func loadCache(path, root string) (cache, bool) {
	value := cache{Version: cacheVersion, Root: root, Directories: map[string]directory{}}
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &value) != nil || value.Version != cacheVersion || value.Root != root || value.Directories == nil {
		return cache{}, false
	}
	return value, true
}

func writeCache(path string, value cache) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(path, data, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
}
