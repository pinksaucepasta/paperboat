package localdaemon

import (
	"testing"

	service "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// Without systemd every user's daemon runs detached, root included; systemd hosts keep the systemd controller.
func TestUserDaemonControllerWithoutSystemd(t *testing.T) {
	old := service.SystemdAvailable
	t.Cleanup(func() { service.SystemdAvailable = old })

	service.SystemdAvailable = func() bool { return false }
	if _, ok := userDaemonController(service.ExecRunner{}, "paperboatd.service", 1000, "/h/.config/systemd/user/paperboatd.service").(service.DetachedController); !ok {
		t.Fatal("non-root without systemd did not get the detached controller")
	}
	if _, ok := userDaemonController(service.ExecRunner{}, "paperboatd.service", 0, "/etc/systemd/system/paperboatd.service").(service.DetachedController); !ok {
		t.Fatal("root without systemd did not get the detached controller")
	}
	service.SystemdAvailable = func() bool { return true }
	if _, ok := userDaemonController(service.ExecRunner{}, "paperboatd.service", 1000, "/x").(service.SystemdController); !ok {
		t.Fatal("a systemd host must keep the user systemd manager")
	}
}
