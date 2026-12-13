//go:build linux || darwin

package daemoncmd

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// An enrolled-less state must end the config-sync part with the registration load named and the
// not-exist cause kept, so the host-child supervisor restarts every part instead of syncing.
func TestCovR2HostChildBRunHostChildConfigSyncRefusesMissingRegistration(t *testing.T) {
	root := shorttemp.Dir(t)
	err := runHostChildConfigSync(context.Background(), root)
	if err == nil || !strings.Contains(err.Error(), "load machine registration") || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want 'load machine registration' wrapping os.ErrNotExist", err)
	}
}

// An identity store that cannot open (here: a relative state root) ends the part with the open
// step named and identity.ErrInvalidStore kept.
func TestCovR2HostChildBRunHostChildConfigSyncRefusesUnopenableIdentity(t *testing.T) {
	err := runHostChildConfigSync(context.Background(), filepath.Join("relative", "identity"))
	if err == nil || !strings.Contains(err.Error(), "open machine identity") || !errors.Is(err, identity.ErrInvalidStore) {
		t.Fatalf("err = %v, want 'open machine identity' wrapping identity.ErrInvalidStore", err)
	}
}

// With a saved registration the part runs the config worker against its server URL and stops
// cleanly (nil) when the host child's context is cancelled.
func TestCovR2HostChildBRunHostChildConfigSyncStopsCleanlyOnCancel(t *testing.T) {
	root := shorttemp.Dir(t)
	t.Setenv("HOME", shorttemp.Dir(t))
	t.Setenv("PAPERBOAT_CONFIG_REPOSITORY_HOSTS", "github.com,gitlab.com")

	store, err := identity.Open(identity.Config{StateRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	key := store.Current()
	if err := store.SaveRegistration(identity.Registration{
		ServerURL: "https://api.example.invalid", MachineID: "machine_covr2b", EnvironmentID: "environment_covr2b",
		PublicKeyID: key.ID, PublicIdentityKey: base64.RawURLEncoding.EncodeToString(key.Public()),
		InboxPath: filepath.Join(root, "inbox"), InstallationGeneration: 1, UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runHostChildConfigSync(ctx, root) }()

	select {
	case err := <-done:
		t.Fatalf("config sync exited while still authorized to run: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("config sync did not stop cleanly on cancel: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("config sync did not stop after cancellation")
	}
}
