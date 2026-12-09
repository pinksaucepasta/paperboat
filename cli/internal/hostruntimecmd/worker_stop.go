package hostruntimecmd

import (
	"io"
	"os/exec"
	"sync"
	"time"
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
