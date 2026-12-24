package tunnellease

import (
	"context"
	"errors"
	"testing"
	"time"
)

var ownerTestTarget = LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}

func TestRuntimeOwnerSessionRegistrySharesReferencesAndAllowsSafeReuse(t *testing.T) {
	runtimeDone := make(chan struct{})
	registry, err := NewRuntimeOwnerSessionRegistry(RuntimeOwnerSessionRegistryConfig{
		AccountID: "account_01", MachineID: "machine_01", RuntimeDone: runtimeDone, MaxSessions: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := registry.OwnerSessionDoneForTarget("account_01", "machine_01", "owner_session_01", "foreground", ownerTestTarget)
	if err != nil {
		t.Fatal(err)
	}
	second, err := registry.OwnerSessionDoneForTarget("account_01", "machine_01", "owner_session_01", "foreground", ownerTestTarget)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("same owner session did not share one runtime lifetime")
	}
	if err := registry.ReleaseOwnerSession("account_01", "machine_01", "owner_session_01"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-first:
		t.Fatal("one concurrent temporary tunnel release closed the shared owner lifetime")
	default:
	}
	if err := registry.ReleaseOwnerSession("account_01", "machine_01", "owner_session_01"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-first:
	case <-time.After(time.Second):
		t.Fatal("final owner release did not close the lifetime")
	}
	reused, err := registry.OwnerSessionDoneForTarget("account_01", "machine_01", "owner_session_01", "foreground", ownerTestTarget)
	if err != nil {
		t.Fatalf("released owner session should be reusable: %v", err)
	}
	if reused == first {
		t.Fatal("reused owner session returned the retired lifetime channel")
	}
	if err := registry.ReleaseOwnerSession("account_01", "machine_01", "owner_session_01"); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeOwnerSessionRegistryReusesCapacityAfterRelease(t *testing.T) {
	runtimeDone := make(chan struct{})
	registry, err := NewRuntimeOwnerSessionRegistry(RuntimeOwnerSessionRegistryConfig{
		AccountID: "account_01", MachineID: "machine_01", RuntimeDone: runtimeDone, MaxSessions: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, ownerSessionID := range []string{"owner_session_01", "owner_session_02", "owner_session_03"} {
		if _, err := registry.OwnerSessionDoneForTarget("account_01", "machine_01", ownerSessionID, "foreground", ownerTestTarget); err != nil {
			t.Fatalf("register %s: %v", ownerSessionID, err)
		}
		if err := registry.ReleaseOwnerSession("account_01", "machine_01", ownerSessionID); err != nil {
			t.Fatalf("release %s: %v", ownerSessionID, err)
		}
	}
}

func TestRuntimeOwnerSessionRegistryBindsAccountMachineAndRuntime(t *testing.T) {
	runtimeDone := make(chan struct{})
	registry, err := NewRuntimeOwnerSessionRegistry(RuntimeOwnerSessionRegistryConfig{AccountID: "account_01", MachineID: "machine_01", RuntimeDone: runtimeDone})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.RegisterMachineOwnerSession("machine_01", "owner_session_local", ownerTestTarget); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.OwnerSessionDoneForTarget("account_02", "machine_01", "owner_session_local", "local_lease", ownerTestTarget); !errors.Is(err, ErrOwnerSessionBinding) {
		t.Fatalf("wrong account error = %v", err)
	}
	if _, err := registry.OwnerSessionDoneForTarget("account_01", "machine_02", "owner_session_01", "foreground", ownerTestTarget); !errors.Is(err, ErrOwnerSessionBinding) {
		t.Fatalf("wrong machine error = %v", err)
	}
	done, err := registry.OwnerSessionDoneForTarget("account_01", "machine_01", "owner_session_01", "foreground", ownerTestTarget)
	if err != nil {
		t.Fatal(err)
	}
	close(runtimeDone)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("runtime shutdown did not close owner lifetime")
	}
	if _, err := registry.OwnerSessionDoneForTarget("account_01", "machine_01", "owner_session_02", "foreground", ownerTestTarget); !errors.Is(err, ErrOwnerSessionRegistryClosed) {
		t.Fatalf("post-shutdown registration error = %v", err)
	}
	if err := registry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeOwnerSessionRegistryRequiresRuntimeLifetime(t *testing.T) {
	if _, err := NewRuntimeOwnerSessionRegistry(RuntimeOwnerSessionRegistryConfig{AccountID: "account_01", MachineID: "machine_01"}); !errors.Is(err, ErrOwnerSessionRegistryInvalid) {
		t.Fatalf("nil runtime lifetime error = %v", err)
	}
	if _, err := NewRuntimeOwnerSessionRegistry(RuntimeOwnerSessionRegistryConfig{AccountID: "account_01", MachineID: "machine_01", RuntimeDone: make(chan struct{}), MaxSessions: 0}); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeOwnerSessionRegistryMachineWideKeysIncludeAccount(t *testing.T) {
	runtimeDone := make(chan struct{})
	registry, err := NewRuntimeOwnerSessionRegistry(RuntimeOwnerSessionRegistryConfig{MachineID: "machine_01", RuntimeDone: runtimeDone, MaxSessions: 2})
	if err != nil {
		t.Fatal(err)
	}
	first, err := registry.OwnerSessionDoneForTarget("account_01", "machine_01", "owner_session_01", "foreground", ownerTestTarget)
	if err != nil {
		t.Fatal(err)
	}
	second, err := registry.OwnerSessionDoneForTarget("account_02", "machine_01", "owner_session_01", "foreground", ownerTestTarget)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("owner session reused lifetime across accounts")
	}
	if err := registry.ReleaseOwnerSession("account_01", "machine_01", "owner_session_01"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-first:
	default:
		t.Fatal("released account lifetime did not close")
	}
	if err := registry.ReleaseOwnerSession("account_02", "machine_01", "owner_session_01"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-second:
	default:
		t.Fatal("released second account lifetime did not close")
	}
}

func TestSignedSharedLeaseOwnerSessionCannotClaimLocalSession(t *testing.T) {
	runtimeDone := make(chan struct{})
	defer close(runtimeDone)
	registry, err := NewRuntimeOwnerSessionRegistry(RuntimeOwnerSessionRegistryConfig{AccountID: "enroller", MachineID: "machine_01", RuntimeDone: runtimeDone})
	if err != nil {
		t.Fatal(err)
	}
	target := LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}
	_, localID, err := registry.RegisterMachineOwnerSession("machine_01", "", target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.OwnerSessionDoneForTarget("teammate", "machine_01", localID, "local_lease", target); !errors.Is(err, ErrOwnerSessionBinding) {
		t.Fatalf("foreign account claimed local session: %v", err)
	}
	first, err := registry.OwnerSessionDoneForTarget("teammate", "machine_01", "browser_nonce", "foreground", target)
	if err != nil {
		t.Fatal(err)
	}
	second, err := registry.OwnerSessionDoneForTarget("another", "machine_01", "browser_nonce", "foreground", target)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("different accounts shared session lifetime")
	}
	if _, err = registry.OwnerSessionDoneForTarget("teammate", "machine_01", "browser_nonce", "foreground", LeaseTarget{Scheme: "http", Address: "127.0.0.1:4000"}); !errors.Is(err, ErrOwnerSessionBinding) {
		t.Fatalf("session target changed: %v", err)
	}
	if err = registry.ReleaseOwnerSession("teammate", "machine_01", "browser_nonce"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-first:
	default:
		t.Fatal("shared session not cleaned")
	}
	select {
	case <-second:
		t.Fatal("unrelated shared session closed")
	default:
	}
}
