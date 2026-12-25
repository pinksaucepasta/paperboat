package inbox

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/filelock"
	"github.com/pinksaucepasta/paperboat/cli/internal/sharedfolder"
)

const (
	// FileIDLength is the length of a file id: hex of 8 bytes.
	FileIDLength = 16
	// idKeyName is Paperboat's own file in the Inbox folder that holds the key of its file ids.
	idKeyName = ".paperboat-ids.key"
)

// idKey makes the ids of one Inbox folder. Our server sees ids (share links, single files), and without the key nobody
// can tell a name from one, or try names against it.
type idKey [32]byte

// unsavedKeys are the keys of Inbox folders that could not take one (a full or read-only disk): ids are then good for
// as long as this process runs, and files can still be listed and deleted.
var unsavedKeys sync.Map // folder -> idKey

// FileID is the id of a path inside the Inbox folder root, slash-separated (a delivered file's is its name). It stays
// the same, so a listing and a later read or delete agree on the file.
func FileID(root, path string) (string, error) {
	key, err := idKeyOf(root)
	if err != nil {
		return "", err
	}
	return key.id(path), nil
}

func (k idKey) id(path string) string {
	mac := hmac.New(sha256.New, k[:])
	mac.Write([]byte(path))
	return hex.EncodeToString(mac.Sum(nil)[:FileIDLength/2])
}

// ValidFileID reports whether id has the shape FileID produces.
func ValidFileID(id string) bool {
	if len(id) != FileIDLength {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil && id == strings.ToLower(id)
}

// idKeyOf reads the key of the Inbox folder root, and makes it the first time. It is read every time: a person may
// empty the folder while the daemon runs.
func idKeyOf(root string) (idKey, error) {
	if key, ok, err := readIDKey(root); ok || err != nil {
		return key, err
	}
	folder := filepath.Clean(linkTarget(root)) // one Inbox may be named by its link and by its folder
	if kept, ok := unsavedKeys.Load(folder); ok {
		return kept.(idKey), nil
	}
	key, err := makeIDKey(root)
	if err == nil {
		return key, nil
	}
	if _, readErr := rand.Read(key[:]); readErr != nil {
		return idKey{}, errors.Join(err, readErr)
	}
	kept, _ := unsavedKeys.LoadOrStore(folder, key)
	return kept.(idKey), nil
}

func makeIDKey(root string) (key idKey, err error) {
	folder := linkTarget(root)
	ctx, cancel := context.WithTimeout(context.Background(), linksLockWait)
	defer cancel()
	unlock, err := filelock.Lock(ctx, filepath.Join(folder, linksLockName))
	if err != nil {
		return key, err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	if made, ok, err := readIDKey(root); ok || err != nil { // another process was first
		return made, err
	}
	if _, err := rand.Read(key[:]); err != nil {
		return key, err
	}
	return key, atomicfile.Write(filepath.Join(folder, idKeyName), key[:], atomicfile.CurrentOwnerOptions(0o600))
}

// readIDKey is not ok when there is no key yet, or the file is not one.
func readIDKey(root string) (key idKey, ok bool, err error) {
	inbox, err := os.OpenRoot(root)
	if err != nil {
		return key, false, err
	}
	defer inbox.Close()
	handle, info, err := sharedfolder.OpenEntry(inbox, idKeyName)
	if errors.Is(err, fs.ErrNotExist) {
		return key, false, nil
	}
	if err != nil {
		return key, false, err // it may be there: a new key would end every share link
	}
	defer handle.Close()
	if info.IsDir() || info.Size() != int64(len(key)) {
		return key, false, nil
	}
	_, err = io.ReadFull(handle, key[:])
	return key, err == nil, err
}
