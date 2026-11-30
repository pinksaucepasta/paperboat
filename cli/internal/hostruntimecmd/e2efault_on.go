//go:build pbe2efault

package hostruntimecmd

import (
	"context"
	"errors"
)

// e2eHostdFaultMode is stamped with -ldflags "-X .../hostruntimecmd.e2eHostdFaultMode=exit|degraded" in builds
// tagged pbe2efault, which only the end-to-end update rollback check (TestE2ECore) makes: a candidate whose hostd
// exits at once, or one whose hostd keeps running but never serves.
var e2eHostdFaultMode string

func e2eHostdFault(ctx context.Context) (bool, error) {
	switch e2eHostdFaultMode {
	case "exit":
		return true, errors.New("e2e fault: hostd exits at once")
	case "degraded":
		<-ctx.Done()
		return true, errors.New("e2e fault: degraded hostd stopped")
	}
	return false, nil
}
