//go:build pbe2efault

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"time"
)

// e2eHostdFaultMode is stamped with -ldflags "-X .../hostruntimecmd.e2eHostdFaultMode=exit|degraded|late" in builds
// tagged pbe2efault, which only the end-to-end update rollback checks make. It acts at the start of `pb daemon __host`,
// before the work socket listens, so the host child never writes "ready" to paperboatd: "exit" dies at once,
// "degraded" stays alive without ever being ready (it ends when paperboatd closes the supervisor pipe), "late" dies
// after a few seconds. The updater then rolls back (ConfirmOrRollback after its ready limit, or EarlyStart at the
// second start).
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
