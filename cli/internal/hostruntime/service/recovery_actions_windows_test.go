//go:build windows

package service

import (
	"testing"
	"time"
)

func TestHostdRestartsWithinASecondForOwnerStopAndStartButCrashLoopsBackOff(t *testing.T) {
	hostd := windowsRecoveryActions("PaperboatHostd")
	if len(hostd) < 3 || hostd[0].Delay > time.Second || hostd[1].Delay > time.Second || hostd[len(hostd)-1].Delay < time.Minute {
		t.Fatalf("hostd ladder %+v", hostd)
	}
	if other := windowsRecoveryActions("PaperboatCarrier"); other[0].Delay != 5*time.Second {
		t.Fatalf("other services keep their ladder: %+v", other)
	}
}
