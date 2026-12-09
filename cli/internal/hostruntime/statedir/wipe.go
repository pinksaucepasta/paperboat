package statedir

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// SignInPaths are the files `pb reset --keep-sign-in` keeps, relative to UserDir().
func SignInPaths() []string {
	return []string{
		filepath.Join("config", "config.json"),
		filepath.Join("config", "credentials"),
		filepath.Join("config", "credentials-location.json"),
	}
}

// UserDirWipe deletes everything inside user/ except the paths in keep (relative to UserDir(), for example
// SignInPaths()), then re-creates the layout with UserDirEnsure. It runs as the login user (pb daemon __userdir
// wipe), never as root, so a link inside user/ can only lead to what that user may delete anyway; links are removed,
// not followed (os.RemoveAll).
func UserDirWipe(keep ...string) error {
	kept := map[string]bool{}
	for _, path := range keep {
		path = filepath.Clean(path)
		if path == "." || filepath.IsAbs(path) || path == ".." || strings.HasPrefix(path, ".."+string(filepath.Separator)) {
			return errors.New("a kept path must be inside the user state directory")
		}
		kept[path] = true
	}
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
	if err := wipeDir(UserDir(), "", kept); err != nil {
		return err
	}
	return UserDirEnsure()
}

func wipeDir(dir, rel string, kept map[string]bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		childRel := filepath.Join(rel, entry.Name())
		child := filepath.Join(dir, entry.Name())
		if kept[childRel] {
			continue
		}
		if keepsBelow(childRel, kept) {
			if entry.Type() != os.ModeDir { // a link, junction or file where a kept path's directory belongs
				errs = append(errs, errors.New(child+" holds a kept path but is not a directory; nothing below it was kept"))
				continue
			}
			errs = append(errs, wipeDir(child, childRel, kept))
			continue
		}
		errs = append(errs, os.RemoveAll(child))
	}
	return errors.Join(errs...)
}

func keepsBelow(rel string, kept map[string]bool) bool {
	prefix := rel + string(filepath.Separator)
	for path := range kept {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}
