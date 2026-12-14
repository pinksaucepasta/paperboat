package localdaemon

import (
	"testing"

	service "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// Without systemd the daemon is the detached supervisor pb pair/login started from its unit under the operator's home; systemd hosts run the
// system unit.
func TestDaemonControllerWithoutSystemd(t *testing.T) {
	old := service.SystemdAvailable
	t.Cleanup(func() { service.SystemdAvailable = old })

	service.SystemdAvailable = func() bool { return false }
	t.Setenv("XDG_STATE_HOME", "")
	if got, want := daemonDeclarationPath("linux", "/h", "paperboatd.service"), "/h/.local/state/paperboat-container/supervisor.service"; got != want {
		t.Fatalf("declaration=%q want %q", got, want)
	}
	if _, ok := daemonController(service.ExecRunner{}, "paperboatd.service", "/h/.config/systemd/user/paperboatd.service").(service.DetachedController); !ok {
		t.Fatal("a host without systemd did not get the detached controller")
	}
	service.SystemdAvailable = func() bool { return true }
	if got, want := daemonDeclarationPath("linux", "/h", "paperboatd.service"), "/etc/systemd/system/paperboatd.service"; got != want {
		t.Fatalf("declaration=%q want %q", got, want)
	}
	if _, ok := daemonController(service.ExecRunner{}, "paperboatd.service", "/x").(service.SystemdController); !ok {
		t.Fatal("a systemd host must run the system unit")
	}
}
