package statedir

import (
	"os"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// ReadRootFile and WriteRootFile expose the trusted root/ file helpers to paperboatd's own packages (rootupdate keeps
// root/update/*.json with them). Stub from P7: P1 owns statedir and may rename these at integration.
//
// WriteRootFile owns the file by usermode.OwnerUID/OwnerGID (root, or the user-mode account): writeTrusted's
// zero-value atomicfile owner is uid 0, which fails in user mode (note for P1).
func ReadRootFile(path string, limit int64) ([]byte, error) { return readTrusted(path, limit) }

func WriteRootFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(path, data, atomicfile.Options{Mode: 0o600, OwnerUID: usermode.OwnerUID(), OwnerGID: usermode.OwnerGID()})
}
