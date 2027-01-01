package machineguard

import (
	"runtime"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

// shared/httptransport ignores exactly the guard's own PAC and honors every other one (a company's local proxy
// agent may serve its PAC on loopback).
func TestLeasePACIsKnownAsOurs(t *testing.T) {
	first, second := newLeasePACURL(), newLeasePACURL()
	if runtime.GOOS != "linux" && LeasePACPort != httptransport.LeasePACPort || !httptransport.IsOwnPAC(first) || first == second {
		t.Fatalf("guard PAC %q then %q, httptransport port %d", first, second, httptransport.LeasePACPort)
	}
}
