//go:build windows

package statedir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const rootDACL = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

// UserDirEnsure creates config\ runtime\ logs\ inside user\; it runs as the login user (pb daemon __userdir
// ensure). They inherit user\'s DACL.
func UserDirEnsure() error {
	info, err := os.Lstat(UserDir())
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return fmt.Errorf("%s is not a directory", UserDir())
	}
	for _, name := range []string{"config", "runtime", "logs"} {
		path := filepath.Join(UserDir(), name)
		if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return fmt.Errorf("%s is not a directory (a link or a file is in its place)", path)
		}
	}
	return nil
}
