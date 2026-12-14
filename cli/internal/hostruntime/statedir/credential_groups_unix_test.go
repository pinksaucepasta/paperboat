//go:build linux || darwin

package statedir

import (
	"runtime"
	"slices"
	"testing"
)

// A Mac admin account easily has 17 groups (staff, everyone, admin, the com.apple.access_* groups...): macOS's
// setgroups refuses more than 16 with EINVAL, which failed every paperboatd child start on such a Mac (Blacksmith
// macOS 26.3 runner, user runner: "fork/exec .../bin/pb: invalid argument"). The primary group stays first.
func TestCredentialGroupsFitsMacOSSetgroupsLimit(t *testing.T) {
	groups := []uint32{12, 20, 61, 79, 80, 81, 264, 33, 98, 100, 204, 250, 395, 398, 399, 400, 701}
	got := CredentialGroups(20, groups)
	want := 17
	if runtime.GOOS == "darwin" {
		want = 16
	}
	primaries := 0
	for _, group := range got {
		if group == 20 {
			primaries++
		}
	}
	if len(got) != want || got[0] != 20 || primaries != 1 {
		t.Fatalf("CredentialGroups = %v (%d), want %d with the primary group 20 first and once", got, len(got), want)
	}
	if got := CredentialGroups(20, nil); !slices.Equal(got, []uint32{20}) {
		t.Fatalf("no supplementary groups: %v", got)
	}
}
