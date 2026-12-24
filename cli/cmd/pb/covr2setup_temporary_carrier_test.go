package main

import (
	"context"
	"encoding/base64"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
)

// covR2SetupSeedTemporaryRegistration plants a registration for machineID at serverURL.
func covR2SetupSeedTemporaryRegistration(t *testing.T, stateRoot, machineID, serverURL string) {
	t.Helper()
	store, err := identity.Open(identity.Config{StateRoot: stateRoot})
	if err != nil {
		t.Fatal(err)
	}
	key := store.Current()
	if err := store.SaveRegistration(identity.Registration{
		ServerURL:              serverURL,
		AccountID:              "account_1",
		MachineID:              machineID,
		EnvironmentID:          machineID,
		PublicKeyID:            key.ID,
		PublicIdentityKey:      base64.RawURLEncoding.EncodeToString(key.Public()),
		InboxPath:              filepath.Join(stateRoot, "inbox"),
		InstallationGeneration: 1,
		UpdatedAt:              time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
}

func covR2SetupAssertTemporaryNotConfigured(t *testing.T, carrier tunnellease.Carrier, err error) {
	t.Helper()
	if carrier != nil {
		t.Fatalf("carrier=%#v, want nil", carrier)
	}
	if !errors.Is(err, ErrTemporaryMachineNotConfigured) {
		t.Fatalf("err=%v, want ErrTemporaryMachineNotConfigured", err)
	}
	if err.Error() != ErrTemporaryMachineNotConfigured.Error() {
		t.Fatalf("err=%q, want %q", err.Error(), ErrTemporaryMachineNotConfigured.Error())
	}
}

func TestCovR2SetupProductionTemporaryCarrierRefusesUnconfiguredMachine(t *testing.T) {
	const machineID = "machine_1"
	target := tunnellease.LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}

	t.Run("nil context", func(t *testing.T) {
		root := t.TempDir()
		t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", root)
		covR2SetupSeedTemporaryRegistration(t, root, machineID, "https://api.example.test")
		//lint:ignore SA1012 This test verifies that a nil context is refused.
		carrier, err := newProductionTemporaryCarrier(nil, target, machineID, "owner_session_01")
		covR2SetupAssertTemporaryNotConfigured(t, carrier, err)
	})

	t.Run("mismatched machine", func(t *testing.T) {
		root := t.TempDir()
		t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", root)
		covR2SetupSeedTemporaryRegistration(t, root, "machine_other", "https://api.example.test")
		carrier, err := newProductionTemporaryCarrier(context.Background(), target, machineID, "owner_session_01")
		covR2SetupAssertTemporaryNotConfigured(t, carrier, err)
	})

	t.Run("no registration", func(t *testing.T) {
		t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", t.TempDir())
		carrier, err := newProductionTemporaryCarrier(context.Background(), target, machineID, "owner_session_01")
		covR2SetupAssertTemporaryNotConfigured(t, carrier, err)
	})

	t.Run("relative state root", func(t *testing.T) {
		t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", "relative-state-root")
		carrier, err := newProductionTemporaryCarrier(context.Background(), target, machineID, "owner_session_01")
		covR2SetupAssertTemporaryNotConfigured(t, carrier, err)
	})

	t.Run("non-https registration", func(t *testing.T) {
		root := t.TempDir()
		t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", root)
		covR2SetupSeedTemporaryRegistration(t, root, machineID, "http://api.example.test")
		carrier, err := newProductionTemporaryCarrier(context.Background(), target, machineID, "owner_session_01")
		covR2SetupAssertTemporaryNotConfigured(t, carrier, err)
	})
}

func TestCovR2SetupProductionTemporaryCarrierBuildsForMatchingRegistration(t *testing.T) {
	const machineID = "machine_1"
	root := t.TempDir()
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", root)
	covR2SetupSeedTemporaryRegistration(t, root, machineID, "https://api.example.test")

	carrier, err := newProductionTemporaryCarrier(context.Background(), tunnellease.LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, machineID, "owner_session_01")
	if err != nil {
		t.Fatalf("err=%v, want nil", err)
	}
	observer, ok := carrier.(*tunnellease.LeaseObserverCarrier)
	if !ok {
		t.Fatalf("carrier type=%T, want *tunnellease.LeaseObserverCarrier", carrier)
	}
	if !observer.NeedsOwnerSessionLease() {
		t.Fatal("production carrier does not mark NeedsOwnerSessionLease")
	}
	if got := observer.LeaseLifecycleOwnership(); got != tunnellease.LeaseLifecycleObserved {
		t.Fatalf("LeaseLifecycleOwnership=%v, want LeaseLifecycleObserved", got)
	}
	auth, err := observer.MachineAuthSource()
	if err != nil || auth == nil {
		t.Fatalf("MachineAuthSource=%v err=%v, want a wired source", auth, err)
	}
	if err := carrier.Close(context.Background()); err != nil {
		t.Fatalf("Close err=%v, want nil", err)
	}
	if err := carrier.Close(context.Background()); err != nil {
		t.Fatalf("second Close err=%v, want nil", err)
	}
}
