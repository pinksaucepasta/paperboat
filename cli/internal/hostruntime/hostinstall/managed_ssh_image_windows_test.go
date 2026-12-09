//go:build windows

package hostinstall

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// P-08: install registers the managed SSH service with an installed pin; a
// rerun of pb setup must recognise that image as Paperboat's own instead of
// calling it a conflict, and still refuse any other image.
func TestPaperboatWindowsServiceImage(t *testing.T) {
	layout := service.Layout{
		Binary:         `C:\Program Files\Paperboat\bin\pb.exe`,
		BinaryRollback: `C:\Program Files\Paperboat\releases\pb.rollback.exe`,
		ReleasesRoot:   `C:\Program Files\Paperboat\releases`,
	}
	for image, want := range map[string]bool{
		`C:\Program Files\Paperboat\bin\pb.exe`:                            true,
		`c:\program files\paperboat\BIN\PB.EXE`:                            true,
		`C:\Program Files\Paperboat\releases\versions\2026.12.08.3\pb.exe`: true,
		`C:\Program Files\Paperboat\releases\versions\2026.12.08.3\PB.exe`: true,
		`C:\Program Files\Paperboat\releases\versions\pb.exe`:              false,
		`C:\Program Files\Paperboat\releases\versions\a\b\pb.exe`:          false,
		`C:\Program Files\Paperboat\releases\versions\..\pb.exe`:           false,
		`C:\Program Files\Paperboat\releases\versions\1\sshd.exe`:          false,
		`C:\Program Files\Paperboat\releases\pb.rollback.exe`:              true,
		`C:\Program Files\Paperboat\releases\pb.rollback`:                  false,
		`C:\Program Files\Paperboat\releases\versions\x:y\pb.exe`:          false,
		`C:\Program Files\Paperboat\bin\..\bin\pb.exe`:                     false,
		`pb.exe`:                            false,
		`C:\Program Files\OpenSSH\sshd.exe`: false,
		`C:\Users\x\pb.exe`:                 false,
	} {
		if got := paperboatWindowsServiceImage(layout, image); got != want {
			t.Errorf("%s: Paperboat's=%t, want %t", image, got, want)
		}
	}
}
