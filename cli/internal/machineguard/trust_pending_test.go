//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestTrustPendingClassification(t *testing.T) {
	if err := trustPending(t.Context(), nil); err != nil {
		t.Fatalf("successful trust became %v", err)
	}
	cause := "The authorization was denied since no user interaction was possible."
	err := trustPending(t.Context(), errors.New(cause))
	if !errors.Is(err, ErrTrustPending) || !strings.Contains(err.Error(), cause) {
		t.Fatalf("pending trust does not keep its cause: %v", err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	err = trustPending(canceled, errors.New(cause))
	if errors.Is(err, ErrTrustPending) || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled trust step was classified as pending: %v", err)
	}
	expired, cancelExpired := context.WithTimeout(t.Context(), 0)
	defer cancelExpired()
	<-expired.Done()
	if err = trustPending(expired, errors.New(cause)); !errors.Is(err, ErrTrustPending) {
		t.Fatalf("an unanswered approval past the trust bound must be pending, not an install failure: %v", err)
	}
}
