//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"testing"
)

// golden G-07 root container (no systemd as PID 1, no systemctl): root uninstall failed final_inventory and
// account_sweep on systemctl (errno 2) and kept the whole installation. Without systemd no unit exists, so its
// commands are skipped and the job inventory is empty.
func TestPurgeWithoutSystemdSkipsSystemctl(t *testing.T) {
	previous := systemdBooted
	systemdBooted = func() bool { return false }
	t.Cleanup(func() { systemdBooted = previous })
	plan, err := newUnixPurgePlan("linux", 4711)
	if err != nil {
		t.Fatal(err)
	}
	sweep := newHostUnixSweep(plan)
	for _, arguments := range [][]string{{"daemon-reload"}, {"stop", "paperboat-hostd-u4711.service"}} {
		if err := sweep.run(context.Background(), "/usr/bin/systemctl", arguments...); err != nil {
			t.Fatalf("systemctl %v without systemd: %v", arguments, err)
		}
	}
	if err := sweep.reloadUnits(context.Background(), []string{"paperboat-hostd-u4711.service"}); err != nil {
		t.Fatalf("reload without systemd: %v", err)
	}
	jobs, err := hostJobs(plan)(context.Background())
	if err != nil || len(jobs) != 0 {
		t.Fatalf("jobs without systemd = %v, %v", jobs, err)
	}
}
