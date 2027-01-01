package e2e

import (
	"path/filepath"
	"testing"
	"time"
)

// TestE2ELinkTiming measures how long links take to serve, stop and survive a restart (server/ee/e2e/testdata/link_timing.py, which
// says what each number is) and logs the numbers; it fails only when a link never serves, stops or comes back. By hand:
// RUN='^TestE2ELinkTiming$' tools/ci/job.sh e2e, several at once for more runs, on the two commits to compare.
func TestE2ELinkTiming(t *testing.T) {
	e := startE2E(t, []string{"e2e-a"})
	machine := e.machines[0]
	e.step("link timing", func() error {
		for from, to := range map[string]string{
			filepath.Join(e.root, "server/ee/e2e/testdata/link_timing.py"): "/home/pbt/link_timing.py",
			filepath.Join(e.work, "pebble-roots.pem"):                      "/home/pbt/roots.pem",
		} {
			if _, err := e.run(time.Minute, "docker", "cp", from, e.ctr(machine)+":"+to); err != nil {
				return err
			}
		}
		if _, err := e.docker(machine, "chmod", "a+r", "/home/pbt/link_timing.py", "/home/pbt/roots.pem"); err != nil {
			return err
		}
		out, err := e.run(35*time.Minute, "docker", "exec", "-u", "pbt", "-e", "HOME=/home/pbt", "-e", "XDG_RUNTIME_DIR=/run/user/1000", "-w", "/home/pbt",
			e.ctr(machine), "python3", "link_timing.py", "--edge", e.gateway, "--cacert", "roots.pem", "--runs", "10")
		t.Log("\n" + out)
		return err
	})
}
