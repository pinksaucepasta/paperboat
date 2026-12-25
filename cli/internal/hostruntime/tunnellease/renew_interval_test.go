package tunnellease

import (
	"testing"
	"time"
)

// F21-168: a background temporary tunnel renews once a minute (the server forgives 5 minutes), a foreground one every 10 s
// (the server forgives 30 s).
func TestRenewIntervalFitsTheServersGraceForTheKindOfLease(t *testing.T) {
	deadline := time.Now().Add(time.Hour)
	if got := renewIntervalFor(OwnerSessionLocalLease, &deadline); got != TunnelLeaseBackgroundRenewInterval {
		t.Fatalf("background temporary tunnel renews every %s", got)
	}
	if got := renewIntervalFor(OwnerSessionLocalLease, nil); got != TunnelLeaseDefaultRenewInterval {
		t.Fatalf("local lease without a deadline renews every %s", got)
	}
	if got := renewIntervalFor("foreground", &deadline); got != TunnelLeaseDefaultRenewInterval {
		t.Fatalf("foreground temporary tunnel renews every %s", got)
	}
	if TunnelLeaseBackgroundRenewInterval*4 > 5*time.Minute {
		t.Fatal("a background temporary tunnel must get several renewals inside the server's 5 minute grace")
	}
}
