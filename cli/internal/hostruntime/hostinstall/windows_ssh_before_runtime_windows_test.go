//go:build windows

package hostinstall

import (
	"os"
	"strings"
	"testing"
)

// Restored from main 15fc66e584 TestWindowsHostServicesInstallSSHBeforeStartingRuntime, adapted to the
// one-service model: the old executeWindowsServiceInstallPlan(ssh, recover, runtime, cleanupSSH) ordering
// boundary was deleted with windows_service_plan.go in the p6 rewrite (bcb3b983ee), and InstallService is one
// long function with no step seam, so the order is checked in its source, as
// service_windows_test.go:TestWindowsControllerInspectChecksSCMBeforeMissingDeclaration does for its plan.
// PaperboatSshd must be set up (and its failure returned) before the Paperboat service is started:
// hostinstall/paperboat_service_windows.go InstallService, setupWindowsSSHD at line 219 before
// startWindowsService at line 222. The WU branch's TestWindowsInstallStopsAtAFailedSSHSetupAndNamesTheStep
// covers the same order behaviourally on that branch's seams; this pins it on the tip's code.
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
	start := strings.Index(body, "startWindowsService(ctx, manager, WindowsServiceName)")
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
