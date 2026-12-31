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
// stopped, it first starts the installed unit and asks again, so pb daemon start and pb doctor --repair never dead-end.
// Starting needs root on Linux and macOS: `sudo pb daemon start` runs, or that exact command is printed. Without a
// service manager (a container) nothing is started.
func AdminDoStarting(ctx context.Context, request adminapi.Request) (adminapi.Response, error) {
	response, err := adminDo(ctx, request)
	if !errors.Is(err, adminapi.ErrUnavailable) {
		return response, err
	}
	switch startErr := startStoppedUnit(ctx); {
	case errors.Is(startErr, hostinstall.ErrNotPrivileged):
		if err := runElevated(ctx, []string{"daemon", "start"}); err != nil {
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
