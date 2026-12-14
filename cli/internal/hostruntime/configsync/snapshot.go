package configsync

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
)

var (
	ErrSnapshotInvalid = errors.New("invalid config snapshot")
	ErrSourceChanged   = errors.New("config source changed while reading")
)

type snapshotFailure struct{ cause error }

func (*snapshotFailure) Error() string { return ErrSnapshotInvalid.Error() }
func (e *snapshotFailure) Unwrap() []error {
	if e == nil || e.cause == nil {
		return []error{ErrSnapshotInvalid}
	}
	return []error{ErrSnapshotInvalid, e.cause}
}

type FileState struct {
	Hash   string      `json:"hash"`
	Bytes  int64       `json:"bytes"`
	Mode   fs.FileMode `json:"mode"`
	Target string      `json:"target,omitempty"`
}

type Snapshot struct {
	Files   map[string]FileState
	Skipped []PathSummary
}

func sameOrInsidePath(path, root string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func hashSnapshotBytes(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}
