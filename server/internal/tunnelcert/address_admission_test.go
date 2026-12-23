package tunnelcert

import (
	"context"
	"testing"
)

func TestAddressReservationRefundAndRetryAfter(t *testing.T) {
	admission := newAddressAdmission()
	reserved, closeReservation, err := admission.Reserve(context.Background(), 3)
	if err != nil {
		t.Fatal(err)
	}
	release, err := admission.Acquire(reserved)
	if err != nil {
		t.Fatal(err)
	}
	release()
	admission.Block(context.Background(), "1")
	if _, err := admission.Acquire(reserved); !isAddressErrorKind(err, AddressPublicationPending) {
		t.Fatalf("reserved request ignored Retry-After: %v", err)
	}
	closeReservation()
	closeReservation()
	admission.mu.Lock()
	remaining := admission.tokens
	admission.mu.Unlock()
	if remaining != addressBurst-1 { // the burst minus the one call actually made
		t.Fatalf("unused credits not refunded exactly once: %f", remaining)
	}
	if len(admission.concurrent) != 0 {
		t.Fatal("reservation leaked concurrency permit")
	}
}
