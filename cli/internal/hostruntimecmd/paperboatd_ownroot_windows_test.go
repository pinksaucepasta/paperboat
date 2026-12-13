//go:build windows

package hostruntimecmd

import (
	"testing"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowstest"
)

// ownRootFilesForTest: root\ files are read back only when SYSTEM or Administrators own them, so the test needs an
// elevated process whose new files Administrators own (as paperboatd's are).
func ownRootFilesForTest(t *testing.T) {
	t.Helper()
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("needs an elevated process")
	}
	windowstest.OwnNewObjectsAsAdministrators(t)
}
