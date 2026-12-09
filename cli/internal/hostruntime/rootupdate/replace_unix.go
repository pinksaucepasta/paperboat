//go:build !windows

package rootupdate

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// stagePattern names the download beside the installed binary (same filesystem, so the swap is one rename).
const stagePattern = ".pb.new-*"

// swapIn renames the verified staged file (in the binary's directory) over binary: the path always names a
// complete executable.
func swapIn(staged, binary, _ string) error {
	if os.Geteuid() == 0 {
		if err := os.Chown(staged, 0, 0); err != nil {
			return err
		}
	}
	//paperboat:allow-source-policy atomic-replacement owner=rootupdate reason=atomic-installed-binary-replace
	if err := os.Rename(staged, binary); err != nil {
		return err
	}
	return syncDir(filepath.Dir(binary))
}

// installBinary copies the file at source beside binary, checks the copy's length and digest, and swaps it in.
func installBinary(source, binary string, length int64, digest, replacedVersion string) error {
	temp, _, _, err := copyVerified(source, filepath.Dir(binary), stagePattern, length, digest)
	if err != nil {
		return err
	}
	if err := swapIn(temp, binary, replacedVersion); err != nil {
		os.Remove(temp)
		return err
	}
	return nil
}

// cleanupReplaced removes staged downloads an interrupted update left beside the binary.
func cleanupReplaced(binary string) {
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(binary), stagePattern))
	for _, match := range matches {
		_ = os.Remove(match)
	}
}

// checkBinaryLocation refuses to replace a binary that root does not own, or that sits in a directory others can
// write: the service may have been started from somewhere other than /usr/local/bin (container images).
func checkBinaryLocation(binary string) error {
	for _, path := range []string{binary, filepath.Dir(binary)} {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != 0 || info.Mode().Perm()&0o022 != 0 || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is not owned by root or is writable by others; it is not updated in place", path)
		}
	}
	return nil
}

func isSyncUnsupported(error) bool { return false }
