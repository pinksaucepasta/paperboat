//go:build windows

package statedir

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

// platformBase is ProgramData\Paperboat from the machine's known folder, never from the environment: an elevated
// process inherits its caller's environment, so a planted ProgramData would move what SYSTEM writes and deletes.
func platformBase() string {
	root, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil || !filepath.IsAbs(root) {
		root = `C:\ProgramData`
	}
	return filepath.Join(root, "Paperboat")
}

func platformRun() string { return filepath.Join(platformBase(), "run") }
