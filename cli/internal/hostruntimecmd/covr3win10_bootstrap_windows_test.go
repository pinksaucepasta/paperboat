//go:build windows

package hostruntimecmd

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile/atomicfiletest"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machinecontrol"
)

// Mutation: bootstrap_windows.go:332-334 falling through from
// runtimeEnrollmentReuse to enroll/renew instead of returning nil must fail
// (the unused control URL is never contacted on the reuse path, and the file
// must stay byte-identical); runtime_enrollment.go:44-45 dropping the reuse
// refusal must fail the second half.
func TestCovR3Win10EnsureWindowsRuntimeEnrollmentReusesMatchingIdentityAndRefusesReuseMismatch(t *testing.T) {
	root := filepath.Join(t.TempDir(), "runtime")
	store, err := identity.Open(identity.Config{StateRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(enrollment.RuntimeIdentity{
		Version: 1, HelperID: "helper_1", MachineID: "machine_1", EnvironmentID: "env_1",
		Credential: strings.Repeat("c", 40), ExpiresAt: time.Now().UTC().Add(time.Hour), KeyID: store.Current().ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	identityPath := filepath.Join(root, "runtime-identity.json")
	atomicfiletest.WriteOwnerOnly(t, identityPath, body)
	if _, err := enrollment.LoadRuntimeIdentity(root, time.Now().UTC()); err != nil {
		t.Fatalf("fixture identity does not load (the wrapper would fall through to enrollment): %v", err)
	}
	before, err := os.ReadFile(identityPath)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	material := bootstrap.Material{
		ControlURL: "https://unused.example.test", UserMachineID: "machine_1",
		EnvironmentID: "env_1", HelperID: "helper_1", ReuseIdentity: false,
	}
	if err := ensureWindowsRuntimeEnrollment(ctx, material, root); err != nil {
		t.Fatalf("matching valid identity was not reused without network: %v", err)
	}
	after, err := os.ReadFile(identityPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("the reuse path rewrote the stored runtime identity")
	}

	// A server that asks to reuse an identity this machine does not have is
	// refused before any network use, and nothing is written.
	material.ReuseIdentity = true
	empty := filepath.Join(t.TempDir(), "runtime")
	err = ensureWindowsRuntimeEnrollment(ctx, material, empty)
	if err == nil || err.Error() != "server attempted to reuse an unavailable or mismatched runtime identity" {
		t.Fatalf("reuse of a missing identity: %v", err)
	}
	if _, statErr := os.Lstat(filepath.Join(empty, "runtime-identity.json")); !os.IsNotExist(statErr) {
		t.Fatalf("the refused reuse created an identity file: %v", statErr)
	}
}

// Mutation: bootstrap_windows.go:375-379 ignoring the NewSource error, or
// returning nil instead of the EnsureInitial error, must fail below; minting
// instead of reusing the stored credential must rewrite machine-control.json
// (and is unreachable here: the control URL is never contacted).
func TestCovR3Win10EnsureWindowsMachineControlKeepsStoredCredentialAndRefusesBadURL(t *testing.T) {
	now := time.Now().UTC()
	root := filepath.Join(t.TempDir(), "runtime")
	store, err := identity.Open(identity.Config{StateRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	key := store.Current()
	if err := store.SaveRegistration(identity.Registration{
		ServerURL: "https://unused.example.test", MachineID: "machine_1", EnvironmentID: "env_1",
		PublicKeyID: key.ID, PublicIdentityKey: base64.RawURLEncoding.EncodeToString(key.Public()),
		InboxPath: filepath.Join(root, "inbox"), InstallationGeneration: 1, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	credential := strings.Repeat("m", 40)
	if err := store.SaveMachineControl(identity.MachineControl{
		MachineID: "machine_1", EnvironmentID: "env_1", InstallationGeneration: 1,
		Credential: credential, ExpiresAt: now.Add(time.Hour), KeyID: key.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if stored, err := store.MachineControl(time.Now().UTC(), 0); err != nil || stored.Credential != credential {
		t.Fatalf("fixture credential does not load (the wrapper would fall through to minting): %v", err)
	}
	controlPath := filepath.Join(root, "machine-control.json")
	before, err := os.ReadFile(controlPath)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := ensureWindowsMachineControl(ctx, bootstrap.Material{ControlURL: "https://unused.example.test"}, root); err != nil {
		t.Fatalf("stored credential was not kept without network: %v", err)
	}
	after, err := os.ReadFile(controlPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("the cached-credential path rewrote machine-control.json")
	}

	if err := ensureWindowsMachineControl(ctx, bootstrap.Material{ControlURL: "http://unused.example.test"}, root); !errors.Is(err, machinecontrol.ErrInvalid) {
		t.Fatalf("non-https control URL: %v, want machinecontrol.ErrInvalid", err)
	}

	// A state root that cannot be opened must surface EnsureInitial's
	// failure, not success: proof the wrapper really called it.
	fileRoot := filepath.Join(t.TempDir(), "runtime")
	if err := os.WriteFile(fileRoot, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = ensureWindowsMachineControl(ctx, bootstrap.Material{ControlURL: "https://unused.example.test"}, fileRoot)
	if !errors.Is(err, machinecontrol.ErrUnavailable) || errors.Is(err, machinecontrol.ErrInvalid) {
		t.Fatalf("unopenable state root: %v, want machinecontrol.ErrUnavailable without ErrInvalid", err)
	}
}

// Mutation: bootstrap_windows.go:391 dropping filepath.Base must fail the
// DOMAIN\alice case (and the backslash check); :392-394 dropping the
// Paperboat fallback must fail the empty/dot/separator cases.
func TestCovR3Win10WindowsAccountNameStripsDomainAndDefaults(t *testing.T) {
	cases := map[string]string{
		`DOMAIN\alice`: "alice",
		`alice`:        "alice",
		``:             "Paperboat",
		`.`:            "Paperboat",
		`\`:            "Paperboat",
	}
	for input, want := range cases {
		got := windowsAccountName(input)
		if got != want {
			t.Errorf("windowsAccountName(%q) = %q, want %q", input, got, want)
		}
		if strings.ContainsRune(got, '\\') {
			t.Errorf("windowsAccountName(%q) = %q still contains a separator OpenSSH would refuse", input, got)
		}
	}
}
