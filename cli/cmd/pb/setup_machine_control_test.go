package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
)

// The running daemon's parts mint a control credential as soon as setup saves the registration. Setup minting another
// one supersedes theirs (machine_not_active, golden 2026.12.17.1): it keeps the credential already saved instead.
func TestSetupKeepsTheControlCredentialAnotherOwnerSaved(t *testing.T) {
	stateRoot := filepath.Join(t.TempDir(), "identity")
	store, err := identity.Open(identity.Config{StateRoot: stateRoot})
	if err != nil {
		t.Fatal(err)
	}
	key := store.Current()
	machine := api.UserMachine{ID: "machine_1", EnvironmentID: "machine_1", InstallationGeneration: 3}
	if err := store.SaveRegistration(identity.Registration{ServerURL: "https://api.example.test", MachineID: machine.ID, EnvironmentID: machine.EnvironmentID, PublicKeyID: key.ID, PublicIdentityKey: base64.RawURLEncoding.EncodeToString(key.Public()), InboxPath: filepath.Join(stateRoot, "inbox"), InstallationGeneration: 3, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	saved := strings.Repeat("d", 48)
	if err := store.SaveMachineControl(identity.MachineControl{MachineID: machine.ID, EnvironmentID: machine.EnvironmentID, InstallationGeneration: 3, Credential: saved, ExpiresAt: time.Now().Add(time.Hour), KeyID: key.ID}); err != nil {
		t.Fatal(err)
	}
	var mints atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mints.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": api.MachineControlCredential{Credential: strings.Repeat("s", 48), ExpiresAt: time.Now().Add(time.Hour)}})
	}))
	defer server.Close()
	client := api.New(server.URL, config.Credential{AccessToken: "fixture-token"}, server.Client())
	if err := saveSetupMachineControl(t.Context(), client, store, stateRoot, machine, key.ID); err != nil {
		t.Fatal(err)
	}
	control, err := store.MachineControl(time.Now(), 0)
	if err != nil || control.Credential != saved || mints.Load() != 0 {
		t.Fatalf("setup minted %d credential(s) and replaced the saved one: %v", mints.Load(), err)
	}
}
