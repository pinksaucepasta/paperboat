//go:build !windows

package rootupdate

import (
	"os"
	"path/filepath"
)

// installBinary replaces binary with the verified file at source: a copy in the same directory, fsynced, then one
// rename, so the path always names a complete executable.
func installBinary(source, binary string, length int64, digest string) error {
	dir := filepath.Dir(binary)
	temp, _, _, err := copyVerified(source, dir, ".pb.new-*", length, digest)
	if err != nil {
		return err
	}
	if err := os.Chown(temp, 0, 0); err != nil && os.Geteuid() == 0 {
		os.Remove(temp)
		return err
	}
	//paperboat:allow-source-policy atomic-replacement owner=rootupdate reason=atomic-installed-binary-replace
	if err := os.Rename(temp, binary); err != nil {
		os.Remove(temp)
		return err
	}
	return syncDir(dir)
}

// cleanupReplaced has nothing to remove on Unix: the rename replaced the old file.
func cleanupReplaced(string) {}

func isSyncUnsupported(error) bool { return false }
