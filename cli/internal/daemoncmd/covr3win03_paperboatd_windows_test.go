//go:build windows

package daemoncmd

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"golang.org/x/sys/windows/svc"
)

// pb daemon outside the Paperboat service refuses with exit 2 and says where paperboatd runs,
// for the foreground flag too: there is no foreground service on Windows.
func TestCovR3Win03RunPaperboatdRefusesOutsideServiceOnWindows(t *testing.T) {
	inService, err := svc.IsWindowsService()
	if err != nil {
		t.Fatal(err)
	}
	if inService {
		t.Skip("needs a non-service process: the test binary is running as a Windows service")
	}
	for _, foreground := range []bool{false, true} {
		var stderr bytes.Buffer
		command := &cobra.Command{Use: "daemon"}
		command.SetErr(&stderr)
		if code := runPaperboatd(context.Background(), command, foreground); code != 2 {
			t.Errorf("foreground=%v: code = %d, want 2 (stderr %q)", foreground, code, stderr.String())
		}
		if !strings.Contains(stderr.String(), "runs as the Paperboat Windows service") {
			t.Errorf("foreground=%v: stderr = %q, want it to name the Windows service", foreground, stderr.String())
		}
	}
}
