package hostruntimecmd

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Status carries why the host child did not start until one reports ready, so an install waiting for readiness
// names the real cause (macOS 2026-12-11: fork/exec ... invalid argument was only in paperboatd.log).
func TestPaperboatdStatusCarriesTheHostChildStartFailure(t *testing.T) {
	platform := &fakePlatform{startErr: errors.New("fork/exec /x/pb: invalid argument")}
	d := testPaperboatd(t, platform)
	stop := supervise(t, d)
	defer stop()
	waitFor(t, "the start failure in status", func() bool {
		return d.Status(context.Background()).HostFailure == "starting the host child failed: fork/exec /x/pb: invalid argument"
	})
	platform.mu.Lock()
	platform.startErr = nil
	platform.mu.Unlock()
	waitFor(t, "a host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 1 })
	_, hosts, _ := platform.snapshot()
	close(hosts[0].ready)
	waitFor(t, "the failure cleared", func() bool { return d.Status(context.Background()).HostFailure == "" })
	hosts[0].exit()
	waitFor(t, "the exit in status", func() bool {
		return strings.Contains(d.Status(context.Background()).HostFailure, "the host child ended at once (exit status 1)")
	})
}
