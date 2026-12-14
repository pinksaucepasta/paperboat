package windowsbuild

import (
	"errors"
	"fmt"
	"testing"
)

// Windows 10 and Server 2019 (every build below Server 2022's 20348) are refused, naming the build; Server 2022,
// Windows 11 and Server 2025 are accepted. Mutation that fails it: MinimumWindowsBuild lowered, or the comparison
// inverted.
func TestWindowsBuildsOlderThanServer2022AreRefused(t *testing.T) {
	for _, build := range []uint32{17763, 19045, 20347} {
		err := refuseWindowsBuild(build)
		var unsupported *UnsupportedWindowsError
		if !errors.As(err, &unsupported) || err.Error() != fmt.Sprintf("Paperboat needs Windows 11, or Windows Server 2022 or newer. This computer runs build %d.", build) {
			t.Errorf("build %d: %v", build, err)
		}
	}
	for _, build := range []uint32{20348, 22000, 26100} {
		if err := refuseWindowsBuild(build); err != nil {
			t.Errorf("build %d refused: %v", build, err)
		}
	}
}
