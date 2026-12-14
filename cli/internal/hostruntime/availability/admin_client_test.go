package availability

import (
	"errors"
	"testing"
	"time"
)

// Restored from 5de27f71b6 availability_windows_test.go (report §4 T2): NewHostClient must refuse a
// non-positive timeout instead of building a client whose every Apply is born expired.
func TestNewHostClientRejectsNonPositiveTimeouts(t *testing.T) {
	for _, timeout := range []time.Duration{0, -time.Second} {
		client, err := NewHostClient("", timeout)
		if client != nil || !errors.Is(err, ErrInvalid) {
			t.Fatalf("timeout %s: client=%v err=%v, want ErrInvalid", timeout, client, err)
		}
	}
	if client, err := NewHostClient("", time.Second); err != nil || client == nil {
		t.Fatalf("positive timeout: client=%v err=%v", client, err)
	}
}
