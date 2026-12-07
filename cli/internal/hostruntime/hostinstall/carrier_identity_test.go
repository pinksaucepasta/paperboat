//go:build linux || darwin || windows

package hostinstall

import (
	"context"
	"errors"
	"os"
	"testing"
)

// The update refusal counts SSH connections into this machine through CarrierOpenSSH, and a count that cannot be
// read never blocks an update. So the read must reach the one system carrier: on a host without one it reports
// the missing descriptor, never an invalid identity.
func TestCarrierOpenSSHReadsTheSystemCarrier(t *testing.T) {
	if _, err := os.Lstat(CarrierConfigPath()); !errors.Is(err, os.ErrNotExist) {
		t.Skip("this host has a Paperboat carrier installed or its directory is unreadable")
	}
	if _, err := CarrierOpenSSH(context.Background()); !errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("open SSH count without a carrier: %v", err)
	}
}
