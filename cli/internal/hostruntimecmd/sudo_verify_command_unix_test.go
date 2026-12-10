//go:build darwin || linux

package hostruntimecmd

import "testing"

// G-33 macOS #3: macOS sudo refuses -H with -v and prints its usage, so the install step fell back to a plain line
// with no spinner for 10.7 s. The verify command carries no sudoHome flags on any OS.
func TestSudoVerifyCommandCarriesNoSudoHomeFlags(t *testing.T) {
	if got := sudoVerifyCommand(t.Context()).Args[1:]; len(got) != 1 || got[0] != "-v" {
		t.Fatalf("sudo verify arguments = %v, want only -v", got)
	}
}
