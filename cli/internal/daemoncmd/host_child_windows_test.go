package daemoncmd

import (
	"strings"
	"testing"
)

// hostd's pipe is the login user's and new on every run: another account cannot create the name first.
func TestHostdPipeIsTheUsersAndNewEachRun(t *testing.T) {
	sid, err := hostdOwnerSID()
	if err != nil {
		t.Fatal(err)
	}
	first, err := hostChildHostdSocket("")
	if err != nil {
		t.Fatal(err)
	}
	second, err := hostChildHostdSocket("")
	if err != nil {
		t.Fatal(err)
	}
	prefix := `\\.\pipe\paperboat-hostd-` + sid + "-"
	if !strings.HasPrefix(first, prefix) || len(first) != len(prefix)+32 || first == second {
		t.Fatalf("hostd pipes %q and %q; want %s<32 random hex> differing per run", first, second, prefix)
	}
}
