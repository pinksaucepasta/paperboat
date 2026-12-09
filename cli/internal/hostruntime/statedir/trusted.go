package statedir

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

// readTrusted reads a root-owned file under root/ with a size limit. openTrusted (per platform) opens it without
// following a symlink and checks the opened file itself (regular, owner root/SYSTEM/Administrators, not writable
// by others), so the file checked is the file read.
func readTrusted(path string, limit int64) ([]byte, error) {
	file, err := openTrusted(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return data, nil
}

// writeTrusted replaces path atomically with mode 0600 in a directory it creates as 0700.
func writeTrusted(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(path, data, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
}
