package hostruntimecmd

import (
	"context"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// configureWorkerStop makes the end of command's context a graceful stop: control (the worker's stdin) is closed,
// which the worker reads as its stop request, and the worker is killed only if it has not exited within grace.
// exec.CommandContext's default kills at once, so a stopping hostd never let its worker send the offline goodbye.
// It returns the one close of control for every other stop path.
func configureWorkerStop(command *exec.Cmd, control io.Closer, grace time.Duration) func() error {
	closeControl := sync.OnceValue(control.Close)
	command.Cancel = closeControl
	command.WaitDelay = grace
	return closeControl
}

// ServiceStopInputEnv tells a workload started by the Windows service entry that its stdin is the service's stop
// pipe (service.ServiceEntryConfig.StopOnInputClose): the service closes it on an SCM stop.
const ServiceStopInputEnv = "PAPERBOAT_SERVICE_STOP_INPUT"

// stopOnServiceInputClose ends the returned context when input closes and the service set ServiceStopInputEnv, the
// SCM stop that a Unix service manager sends as SIGTERM. The variable is removed so this process's children do not
// read it. Without it the context is ctx unchanged.
func stopOnServiceInputClose(ctx context.Context, input io.Reader) (context.Context, context.CancelFunc) {
	if os.Getenv(ServiceStopInputEnv) != "1" {
		return ctx, func() {}
	}
	_ = os.Unsetenv(ServiceStopInputEnv)
	stopped, cancel := context.WithCancel(ctx)
	go func() {
		defer safego.Report()
		_, _ = io.Copy(io.Discard, input)
		cancel()
	}()
	return stopped, cancel
}
