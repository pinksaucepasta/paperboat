//go:build windows

package hostruntimecmd

import "testing"

// rootStateForTest gives the test a state directory whose root\ only SYSTEM and Administrators may write, as paperboatd's
// is: root\ files are read back only then (an elevated process; the test is in the elevated list).
func rootStateForTest(t *testing.T) { trustedRootForTest(t) }
