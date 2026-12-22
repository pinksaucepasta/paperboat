//go:build !windows

package hostruntimecmd

import (
	"bytes"
	"encoding/base64"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
)

func TestFreshBootstrapCannotReplaceExistingEnrollment(t *testing.T) {
	// The bootstrap below must reach the enrollment guard, never a real privileged install (per-test stub;
	// the package init() fake this replaces covered this test too).
	stubPairingInstalled(t, true, nil)
	root := t.TempDir()
	store, err := identity.Open(identity.Config{StateRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	key := store.Current()
	if err := store.SaveRegistration(identity.Registration{ServerURL: "https://api.example.test", MachineID: "machine_1", EnvironmentID: "env_1", PublicKeyID: key.ID, PublicIdentityKey: base64.RawURLEncoding.EncodeToString(key.Public()), InboxPath: filepath.Join(root, "inbox"), InstallationGeneration: 1, UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := rejectFreshBootstrapOverEnrollment(store, bootstrap.ErrResumeNotFound); err == nil || !strings.Contains(err.Error(), "pb uninstall") || !strings.Contains(err.Error(), "pb setup --name <machine-alias>") {
		t.Fatalf("guard error=%v", err)
	}
	var output, failure bytes.Buffer
	code := Execute(t.Context(), []string{"bootstrap", "--server", "https://api.example.test", "--name", "test-machine", "--state-root", root}, strings.NewReader(""), &output, &failure)
	if code == 0 || !strings.Contains(failure.String(), "pb setup --name <machine-alias>") {
		t.Fatalf("existing enrollment refusal lost recovery: code=%d output=%q", code, failure.String())
	}
	registration, err := store.Registration()
	if err != nil || registration.MachineID != "machine_1" || registration.PublicKeyID != key.ID {
		t.Fatal("refused pairing changed existing enrollment")
	}
	if err := rejectFreshBootstrapOverEnrollment(store, nil); err != nil {
		t.Fatalf("resume was blocked: %v", err)
	}
}

// Runtime enrollment clears the working credential; the journal keeps its own copy, so a later save is still valid.
func TestBootstrapMaterialCheckpointSurvivesCredentialConsumption(t *testing.T) {
	root, now := t.TempDir(), time.Now().UTC()
	material := testClientBootstrapMaterial("https://control.example.test", now.Add(time.Hour))
	publicKey := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	record := bootstrap.NewResumeRecord(material.ControlURL, publicKey, "token", "Laptop", strings.Repeat("v", 40), now.Add(time.Hour))
	record.PairingStarted, record.Material = true, &material
	if err := checkpointBootstrapMaterial(root, material, &record); err != nil {
		t.Fatal(err)
	}
	credential := material.EnrollmentCredential
	material.EnrollmentCredential = ""
	record.RuntimeEnrolled = true
	if err := bootstrap.SaveResume(root, record); err != nil {
		t.Fatalf("checkpoint after credential consumption: %v", err)
	}
	reloaded, err := bootstrap.LoadResume(root, record.ServerURL, publicKey, "", "Laptop", now)
	if err != nil || reloaded.Material.EnrollmentCredential != credential {
		t.Fatalf("journal lost its material: %v", err)
	}
}
