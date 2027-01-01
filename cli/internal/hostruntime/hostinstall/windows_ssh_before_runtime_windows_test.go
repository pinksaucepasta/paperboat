//go:build windows

package hostinstall

import (
	"os"
	"strings"
	"testing"
)

// PaperboatSshd must be set up, and its failure returned, before the Paperboat service is started.
// InstallService has no step seam, so the order is checked in its source.
func TestWindowsHostServicesInstallSSHBeforeStartingRuntime(t *testing.T) {
	source, err := os.ReadFile("paperboat_service_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	install := strings.Index(text, "func InstallService(")
	if install < 0 {
		t.Fatal("InstallService not found")
	}
	body := text[install:]
	setup := strings.Index(body, "setupWindowsSSHD(ctx, request.UserSID)")
	start := strings.Index(body, "startPaperboat(ctx, manager, name)")
	if setup < 0 || start < 0 {
		t.Fatalf("InstallService SSH setup (%d) or service start (%d) not found", setup, start)
	}
	if setup >= start {
		t.Fatal("InstallService starts the Paperboat service before setting up PaperboatSshd")
	}
	// A failed SSH setup stops the install: its error branch returns before the start below it.
	if between := body[setup:start]; !strings.Contains(between, "return err") {
		t.Fatal("InstallService does not return a failed PaperboatSshd setup before starting the service")
	}
}
