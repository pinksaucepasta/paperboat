//go:build linux || darwin

package main

import "testing"

// On Linux `sudo pb update --from` built the install request for root and the privileged step refused it.
func TestSudoUpdateRunsAsTheRecordedOperator(t *testing.T) {
	token := installedToken(t)
	owner := nonRootTokenOwner(t, token)
	for _, c := range []struct {
		platform string
		euid     int
		want     bool
	}{
		{"linux", 0, true},
		{"darwin", 0, false}, // macOS acts for the sudo user instead
		{"linux", owner, false},
	} {
		restore := fakeOperatorInstall(t, token, c.euid)
		var reexec *installedOperator
		runAsOperator = func(operator installedOperator) error { reexec = &operator; return nil }
		err := updateRunsAsOperator(c.platform)
		restore()
		if err != nil || (reexec != nil) != c.want || c.want && reexec.uid != owner {
			t.Fatalf("%s euid %d: reexec=%+v err=%v", c.platform, c.euid, reexec, err)
		}
	}
}
