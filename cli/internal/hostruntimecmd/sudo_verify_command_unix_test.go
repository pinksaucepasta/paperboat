//go:build darwin || linux

package hostruntimecmd

import "testing"

// The verify command carries no sudoHome flags on any OS: macOS sudo refuses -H with -v.
func TestSudoVerifyCommandCarriesNoSudoHomeFlags(t *testing.T) {
	if got := sudoVerifyCommand(t.Context()).Args[1:]; len(got) != 1 || got[0] != "-v" {
		t.Fatalf("sudo verify arguments = %v, want only -v", got)
	}
}
