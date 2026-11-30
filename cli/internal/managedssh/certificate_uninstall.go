package managedssh

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// UninstallManagedCertificates removes this computer's managed SSH certificates (~/.ssh/paperboat-managed-ssh-certs:
// "<alias>-cert.pub" and its "<alias>-used" marker) and the directory when nothing else is in it. A directory that
// is a link or not this user's is left alone; files Paperboat did not name are kept.
func UninstallManagedCertificates(home string, ownerUID uint32) error {
	if !filepath.IsAbs(home) || filepath.Clean(home) != home {
		return ErrManagedIdentityFileConflict
	}
	directory := filepath.Dir(ManagedCertificatePath(home, "x"))
	info, err := os.Lstat(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !certificateDirectoryOwnedBy(directory, info, ownerUID) {
		return ErrManagedIdentityFileConflict
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	var result error
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasSuffix(name, "-cert.pub") && !strings.HasSuffix(name, "-used") {
			continue
		}
		if err := os.Remove(filepath.Join(directory, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
		}
	}
	if result != nil {
		return result
	}
	if remaining, err := os.ReadDir(directory); err == nil && len(remaining) > 0 {
		return nil // the user's own files: keep them and the directory
	}
	if err := os.Remove(directory); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
