package daemoncmd

import "testing"

func TestDaemonDialsTheGuardExceptInANonRootContainer(t *testing.T) {
	previousMode, previousEUID := inContainerMode, daemonEUID
	t.Cleanup(func() { inContainerMode, daemonEUID = previousMode, previousEUID })
	for _, c := range []struct {
		container bool
		euid      int
		skip      bool
	}{{false, 0, false}, {false, 1000, false}, {true, 0, false}, {true, 1000, true}} {
		inContainerMode = func() bool { return c.container }
		daemonEUID = func() int { return c.euid }
		if got := containerSkipsGuard(); got != c.skip {
			t.Fatalf("container=%v euid=%d: skip=%v, want %v", c.container, c.euid, got, c.skip)
		}
	}
}
