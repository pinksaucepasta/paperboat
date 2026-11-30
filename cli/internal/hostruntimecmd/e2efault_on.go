//go:build pbe2efault

package hostruntimecmd

import (
	"context"
	"errors"
	"os"
	"time"
)

// e2eHostdFaultMode is stamped with -ldflags "-X .../hostruntimecmd.e2eHostdFaultMode=exit|degraded|late" in builds
// tagged pbe2efault, which only the end-to-end update rollback check (TestE2ECore) makes: a candidate whose hostd
// exits at once, one whose hostd keeps running but never serves,
// or one that serves and then dies a few seconds later (the old generation still answers /healthz then).
var e2eHostdFaultMode string

func e2eHostdFault(ctx context.Context) (bool, error) {
	switch e2eHostdFaultMode {
	case "exit":
		return true, errors.New("e2e fault: hostd exits at once")
	case "degraded":
		<-ctx.Done()
		return true, errors.New("e2e fault: degraded hostd stopped")
	case "late":
		go func() {
			time.Sleep(6 * time.Second)
			os.Exit(1)
		}()
	}
	return false, nil
}
