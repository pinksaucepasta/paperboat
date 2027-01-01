//go:build darwin || linux

package hostruntimecmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

var errUnsafeManualDirectory = errors.New("the manual directory is below one that others than root can change")

// prepareSystemManualDirectory makes path (the system man1 directory root writes pb's manuals into) while proving
// no other account can redirect the write: every component, from /, must be a real directory owned by root and not
// writable by group or others, checked before the next one is created below it. An unsafe existing component is
// refused, never repaired (Intel Homebrew's user-owned /usr/local/share, a group-writable /usr/local): the manuals
// are skipped there, as main's update refresh skipped them.
func prepareSystemManualDirectory(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("manual directory %s is not an absolute clean path", path)
	}
	current := string(filepath.Separator)
	components := append([]string{""}, strings.Split(strings.TrimPrefix(path, current), string(filepath.Separator))...)
	for _, component := range components {
		if component != "" {
			current = filepath.Join(current, component)
		}
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			if err = os.Mkdir(current, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
				return fmt.Errorf("creating %s: %w", current, err)
			}
			info, err = os.Lstat(current)
		}
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o022 != 0 || !ok || stat.Uid != 0 {
			return fmt.Errorf("%w: %s (mode %s)", errUnsafeManualDirectory, current, info.Mode())
		}
	}
	return nil
}
