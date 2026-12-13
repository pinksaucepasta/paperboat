package native

import (
	"errors"
	"fmt"
	"testing"
)

// The local API branches on this exact code (errors.As to
// interface{ LocalAPICode() string }) to tell the user to try again, and the
// wrapped cause must stay reachable through Unwrap.
func TestCovR2Http3UnconfirmedErrorLocalAPICode(t *testing.T) {
	sentinel := errors.New("covR2Http3 sentinel cause")
	err := &unconfirmedError{err: sentinel}

	if got := err.LocalAPICode(); got != "peer_setup_unconfirmed" {
		t.Fatalf("LocalAPICode() = %q; want %q", got, "peer_setup_unconfirmed")
	}
	var coded interface{ LocalAPICode() string }
	if !errors.As(err, &coded) || coded.LocalAPICode() != "peer_setup_unconfirmed" {
		t.Fatalf("errors.As to LocalAPICode did not yield peer_setup_unconfirmed for %v", err)
	}
	wrapped := fmt.Errorf("open stream: %w", err)
	var wrappedCoded interface{ LocalAPICode() string }
	if !errors.As(wrapped, &wrappedCoded) || wrappedCoded.LocalAPICode() != "peer_setup_unconfirmed" {
		t.Fatalf("errors.As through a wrap did not yield peer_setup_unconfirmed for %v", wrapped)
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("errors.Is(err, sentinel) = false; Unwrap must reach the cause")
	}
}
