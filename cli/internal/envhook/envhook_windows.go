//go:build windows

package envhook

import (
	"io/fs"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// DocumentsDir is the Documents folder PowerShell keeps its profiles
// in, wherever the user redirected it (OneDrive); home is the fallback.
func DocumentsDir(home string) string {
	if dir, err := windows.KnownFolderPath(windows.FOLDERID_Documents, windows.KF_FLAG_DEFAULT); err == nil {
		return dir
	}
	return filepath.Join(home, "Documents")
}

// rcOwner: a Windows profile keeps the protected per-user DACL atomicfile writes.
func rcOwner(string, fs.FileInfo) (int, int, error) { return -1, -1, nil }
