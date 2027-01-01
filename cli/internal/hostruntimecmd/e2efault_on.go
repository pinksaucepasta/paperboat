//go:build pbe2efault

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"time"
)

// e2eHostdFaultMode is set with -ldflags -X in builds tagged pbe2efault, used only by the update
// rollback checks. It acts at the start of `pb daemon __host`, so the child never writes "ready":
// "exit" dies at once, "degraded" stays alive never ready, "late" dies after a few seconds. The
// updater then rolls back.
var e2eHostdFaultMode string

const e2eLateAfter = 6 * time.Second

func E2EHostChildFault(ctx context.Context, supervisor io.Reader) error {
	switch e2eHostdFaultMode {
	case "exit":
		return errors.New("e2e fault: the host child exits at once")
	case "degraded":
		if supervisor != nil {
			_, _ = io.Copy(io.Discard, supervisor)
		} else {
			<-ctx.Done()
		}
		return errors.New("e2e fault: the degraded host child stopped")
	case "late":
		select {
		case <-ctx.Done():
		case <-time.After(e2eLateAfter):
		}
		return errors.New("e2e fault: the host child exited late")
	}
	return nil
}
