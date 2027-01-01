// Package userpaths is the one way to Paperboat's folders inside an account's own configuration and cache folders. A name
// that uninstall does not know (ownedpaths) is refused, so nothing can be created there that stays behind.
package userpaths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/adrg/xdg"
	"github.com/pinksaucepasta/paperboat/cli/internal/ownedpaths"
)

var ErrInvalid = errors.New("canonical user path is invalid")

// Config is name in Paperboat's folder in the account's configuration folder.
func Config(name string) (string, error) { return owned(configFolder, name) }

// Cache is name in Paperboat's folder in the account's cache folder; on Windows that is %LOCALAPPDATA%\Paperboat.
func Cache(name string) (string, error) { return owned(cacheFolder, name) }

// Folders are the two folders, for their removal.
func Folders() []string {
	var folders []string
	for _, folder := range []func() (string, error){configFolder, cacheFolder} {
		if path, err := folder(); err == nil {
			folders = append(folders, path)
		}
	}
	return folders
}

// Downloads is name in the user's Downloads folder: XDG_DOWNLOAD_DIR on Linux (~/Downloads when unset), the known folder
// on Windows.
func Downloads(name string) (string, error) {
	base := filepath.Clean(xdg.UserDirs.Download)
	if !filepath.IsAbs(base) || !filepath.IsLocal(name) {
		return "", ErrInvalid
	}
	return filepath.Join(base, name), nil
}

func configFolder() (string, error) {
	//paperboat:allow-source-policy raw-user-path owner=userpaths reason=the-one-place-that-resolves-it
	return folder(os.UserConfigDir())
}

func cacheFolder() (string, error) {
	//paperboat:allow-source-policy raw-user-path owner=userpaths reason=the-one-place-that-resolves-it
	return folder(os.UserCacheDir())
}

func folder(base string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(base) {
		return "", ErrInvalid
	}
	if runtime.GOOS == "linux" {
		return filepath.Join(base, "paperboat"), nil
	}
	return filepath.Join(base, "Paperboat"), nil
}

func owned(folder func() (string, error), name string) (string, error) {
	if name = filepath.FromSlash(name); !filepath.IsLocal(name) || filepath.Clean(name) != name || !ownedpaths.UserFile(name) {
		return "", fmt.Errorf("%w: uninstall does not know %q; add it to ownedpaths", ErrInvalid, name)
	}
	base, err := folder()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, name), nil
}
