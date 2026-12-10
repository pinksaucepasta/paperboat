package daemoncmd

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
)

// startStoppedUnit starts paperboatd's installed unit when the service manager has it stopped; runElevated runs pb
// as an administrator. Variables for tests.
var (
	startStoppedUnit = hostinstall.StartStoppedService
	runElevated      = adminclient.RunElevated
)

// AdminDoStarting sends request to paperboatd as adminDo does. When paperboatd does not answer because its unit was
// stopped (systemctl stop, launchctl bootout, Stop-Service), it first starts the installed unit as install does and
// asks again, so pb service start and pb doctor --repair never dead-end on a stopped service (P-14). Starting needs
// root on Linux and macOS: `sudo pb service start` runs (it stays root; a sudo'd pb doctor becomes the login user
// again), or that exact command is printed. Without a service manager (a container) nothing is started.
func AdminDoStarting(ctx context.Context, request adminapi.Request) (adminapi.Response, error) {
	response, err := adminDo(ctx, request)
	if !errors.Is(err, adminapi.ErrUnavailable) {
		return response, err
	}
	switch startErr := startStoppedUnit(ctx); {
	case errors.Is(startErr, hostinstall.ErrNotPrivileged):
		if err := runElevated(ctx, []string{"service", "start"}); err != nil {
			return response, err
		}
	case errors.Is(startErr, hostinstall.ErrNotInstalled):
		fix := hostruntimecmd.ServiceInstallFix()
		return response, &adminclient.Refusal{Message: "Paperboat is not installed on this computer. Run `" + fix + "`.", Cause: startErr}
	case startErr != nil:
		return response, startErr
	}
	return adminDo(ctx, request)
}
