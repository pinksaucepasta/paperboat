package tunnellease

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestMachineLeaseRuntimePreservesRegistrationReadFailure(t *testing.T) {
	stateRoot, _ := newMachineAttachmentIdentity(t)
	if err := os.Remove(filepath.Join(stateRoot, "machine-registration.json")); err != nil {
		t.Fatal(err)
	}
	_, err := NewMachineLeaseRuntime(MachineLeaseRuntimeConfig{
		ControlURL: "https://api.example.test", StateRoot: stateRoot, RunContext: context.Background(),
	})
	if !errors.Is(err, ErrMachineLeaseRuntimeInvalid) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("registration failure = %v", err)
	}
}
