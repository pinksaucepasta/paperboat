package windowsopenssh

import "testing"

func TestServiceRestorePlanPutsBackWhatTheInstallerChanged(t *testing.T) {
	const system, programFiles = `C:\Windows\System32\OpenSSH\sshd.exe`, `"C:\Program Files\OpenSSH\sshd.exe"`
	const auto, manual, disabled = 2, 3, 4
	for _, test := range []struct {
		name                string
		before, current     serviceState
		update, stop, start bool
	}{
		{"unchanged", serviceState{system, auto, false, true}, serviceState{system, auto, false, true}, false, false, false},
		{"case and spacing of the image", serviceState{system, auto, false, true}, serviceState{" " + system + " ", auto, false, true}, false, false, false},
		// Azure Windows Server 2022, 2026-12-14: the MSI re-pointed the running sshd at its own binary.
		{"re-pointed running sshd restarts on its own image", serviceState{system, auto, false, true}, serviceState{programFiles, auto, false, true}, true, true, true},
		{"re-pointed sshd the installer left stopped starts", serviceState{system, auto, false, true}, serviceState{programFiles, auto, false, false}, true, false, true},
		{"stopped sshd the installer started stops", serviceState{system, manual, false, false}, serviceState{programFiles, auto, false, true}, true, true, false},
		{"ssh-agent set to auto goes back to disabled", serviceState{system, disabled, false, false}, serviceState{system, auto, false, false}, true, false, false},
		{"delayed start", serviceState{system, auto, true, true}, serviceState{system, auto, false, true}, true, false, false},
	} {
		update, stop, start := serviceRestorePlan(test.before, test.current)
		if update != test.update || stop != test.stop || start != test.start {
			t.Errorf("%s: update=%t stop=%t start=%t, want %t %t %t", test.name, update, stop, start, test.update, test.stop, test.start)
		}
	}
}
