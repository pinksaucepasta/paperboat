package api

import (
	"errors"
	"testing"
)

// Telemetry walks Unwrap only, so the reason a lease was refused must stay in the error tree.
func TestTunnelLeaseDomainRefusalKeepsItsCause(t *testing.T) {
	err := validateLeaseDomainSummaries(TunnelLease{Domains: []TunnelDomain{{}}})
	if !errors.Is(err, ErrTunnelLeaseInvalid) {
		t.Fatalf("error = %v, want ErrTunnelLeaseInvalid", err)
	}
	wrapped, ok := err.(interface{ Unwrap() []error })
	if !ok || len(wrapped.Unwrap()) != 2 {
		t.Fatalf("error %v does not carry its cause", err)
	}
	if want := "invalid temporary tunnel: invalid domain at index 0: paperboat-server returned an unsafe tunnel response"; err.Error() != want {
		t.Fatalf("text = %q, want %q", err.Error(), want)
	}
}
