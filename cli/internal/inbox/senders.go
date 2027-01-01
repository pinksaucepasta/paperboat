package inbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/filelock"
	"github.com/pinksaucepasta/paperboat/cli/internal/sharedfolder"
	"github.com/pinksaucepasta/paperboat/shared/maintenance"
)

const (
	// sendersName is Paperboat's own file in the Inbox folder that says who sent what is there, under the lock of the
	// share link paths.
	sendersName  = ".paperboat-senders.json"
	sendersLimit = 1000
	// sendersReadLimit holds sendersLimit entries of the longest names, every byte escaped.
	sendersReadLimit = 32 << 20
)

// Sender is who sent a delivered item: a person and the machine it came from; each can be unknown.
type Sender struct {
	Name    string `json:"name,omitempty"`
	Machine string `json:"machine,omitempty"`
}

func (s Sender) String() string {
	if s.Name != "" && s.Machine != "" {
		return s.Name + " on " + s.Machine
	}
	return s.Name + s.Machine
}

// sentItem is an item as it arrived. Another one put under its name by hand has another size or time, and no sender.
type sentItem struct {
	Sender
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
	At       time.Time `json:"at"`
}

func (s sentItem) is(file File) bool {
	return s.Size == file.Size && s.Modified.Equal(file.ReceivedAt)
}

type sendersFile struct {
	Items map[string]sentItem `json:"items"` // by name in the Inbox folder
}

// NoteSender remembers who sent the item just delivered at path; without a sender it does nothing. A caller goes on when
// it fails: the item is there, only its row names nobody.
func NoteSender(path string, sender Sender) error {
	sender = Sender{Name: maintenance.Clean(sender.Name), Machine: maintenance.Clean(sender.Machine)}
	if sender == (Sender{}) {
		return nil
	}
	return changeSenders(filepath.Dir(path), func(folder *os.Root, items map[string]sentItem) error {
		maps.DeleteFunc(items, func(name string, item sentItem) bool {
			info, err := folder.Lstat(name)
			return err != nil || !item.is(fileOf(info))
		})
		info, err := folder.Lstat(filepath.Base(path))
		if err != nil {
			return err
		}
		file := fileOf(info)
		items[file.Name] = sentItem{Sender: sender, Size: file.Size, Modified: file.ReceivedAt, At: time.Now().UTC()}
		names := slices.SortedFunc(maps.Keys(items), func(a, b string) int {
			return cmp.Or(items[b].At.Compare(items[a].At), strings.Compare(a, b))
		})
		for _, name := range names[min(len(names), sendersLimit):] {
			delete(items, name)
		}
		return nil
	})
}

// forgetSender drops the sender of a removed item.
func forgetSender(inbox *os.Root, name string) error {
	if items, err := readSenders(inbox); err != nil || items[name] == (sentItem{}) {
		return err
	}
	return changeSenders(inbox.Name(), func(_ *os.Root, items map[string]sentItem) error {
		delete(items, name)
		return nil
	})
}

func changeSenders(path string, change func(*os.Root, map[string]sentItem) error) (err error) {
	path = linkTarget(path)
	folder, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer folder.Close()
	ctx, cancel := context.WithTimeout(context.Background(), linksLockWait)
	defer cancel()
	unlock, err := filelock.Lock(ctx, filepath.Join(path, linksLockName))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	items, err := readSenders(folder)
	if err != nil {
		return err
	}
	if err := change(folder, items); err != nil {
		return err
	}
	body, err := json.Marshal(sendersFile{Items: items})
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(path, sendersName), body, atomicfile.CurrentOwnerOptions(0o600))
}

func readSenders(folder *os.Root) (map[string]sentItem, error) {
	data, err := readOwnFile(folder, sendersName, sendersReadLimit)
	if err != nil {
		return nil, err
	}
	var file sendersFile
	if json.Unmarshal(data, &file) != nil || file.Items == nil {
		return map[string]sentItem{}, nil
	}
	return file.Items, nil
}

// nameSenders fills in who sent the delivered items among files. What cannot be read names nobody.
func nameSenders(inbox *os.Root, files []File) {
	items, err := readSenders(inbox)
	if err != nil {
		return
	}
	for i, file := range files {
		if item, ok := items[file.Path]; ok && item.is(file) {
			files[i].Sender = item.Sender
		}
	}
}

// readOwnFile reads one of Paperboat's own files in an Inbox folder: nothing when it is missing, not a plain file or
// larger than limit.
func readOwnFile(folder *os.Root, name string, limit int64) ([]byte, error) {
	handle, info, err := sharedfolder.OpenEntry(folder, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer handle.Close()
	if info.IsDir() {
		return nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(handle, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, err
	}
	return data, nil
}
