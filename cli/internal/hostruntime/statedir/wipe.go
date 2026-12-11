package statedir

import (
	"errors"
	"os"
	"path/filepath"
)

// UserDirWipe deletes everything inside user/, then re-creates the layout with UserDirEnsure. It runs as the login
// user (pb daemon __userdir wipe), never as root, so a link inside user/ can only lead to what that user may delete
// anyway; links are removed, not followed (os.RemoveAll).
func UserDirWipe() error {
	info, err := os.Lstat(UserDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New(UserDir() + " is not a directory")
	}
	if !ownedByCaller(info) {
		return errors.New(UserDir() + " is wiped by its owner, the login user (pb daemon __userdir), not as root")
	}
	entries, err := os.ReadDir(UserDir())
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		errs = append(errs, os.RemoveAll(filepath.Join(UserDir(), entry.Name())))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return UserDirEnsure()
}
