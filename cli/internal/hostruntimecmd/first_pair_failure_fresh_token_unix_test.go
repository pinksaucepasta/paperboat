//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
)

// A first pair whose failure the server accepted leaves no registration, so the next pair with a new token is not
// refused as "already enrolled", and the error says to get a new enrollment. An unreported failure keeps everything
// and still says to reuse the token file. The machine key is kept either way.
func TestReportedFirstPairFailureAllowsFreshPairWithNewToken(t *testing.T) {
	for _, reported := range []bool{true, false} {
		root := enrolledStateRoot(t, "helper_fresh", "env_fresh")
		store, err := identity.Open(identity.Config{StateRoot: root})
		if err != nil {
			t.Fatal(err)
		}
		key := store.Current()
		if err := store.SaveRegistration(identity.Registration{ServerURL: "https://api.example.test", MachineID: "machine_env_fresh", EnvironmentID: "env_fresh", PublicKeyID: key.ID, PublicIdentityKey: "key", InboxPath: filepath.Join(root, "inbox"), InstallationGeneration: 1, UpdatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"machine-control.json", "peer-endpoint.json"} {
			if err := os.WriteFile(filepath.Join(root, name), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		status := http.StatusAccepted
		if !reported {
			status = http.StatusConflict
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		material := bootstrap.Material{ControlURL: server.URL, HelperID: "helper_fresh", EnvironmentID: "env_fresh", PairingID: "ume_fresh", EnrollmentID: "henr_fresh", EnrollmentCredential: "one-time-enrollment"}
		failure := failBootstrapBeforeRuntime(context.Background(), errors.New("artifact rejected"), material, root, "artifact_verification")
		server.Close()
		refusal := rejectFreshBootstrapOverEnrollment(store, bootstrap.ErrResumeNotFound)
		message := failure.Error()
		if reported && (refusal != nil || !strings.Contains(message, "create a new enrollment with Add machine") || strings.Contains(message, "same enrollment token")) {
			t.Fatalf("reported failure: refusal=%v message=%q", refusal, message)
		}
		if !reported && (refusal == nil || !strings.Contains(message, "retry pairing with the same enrollment token file")) {
			t.Fatalf("unreported failure: refusal=%v message=%q", refusal, message)
		}
		for _, name := range []string{"runtime-identity.json", "machine-registration.json", "machine-control.json", "peer-endpoint.json"} {
			if _, err := os.Lstat(filepath.Join(root, name)); reported != errors.Is(err, os.ErrNotExist) {
				t.Fatalf("reported=%v: %s presence wrong: %v", reported, name, err)
			}
		}
		if _, err := os.Lstat(filepath.Join(root, "machine-identity.json")); err != nil {
			t.Fatalf("machine key removed: %v", err)
		}
	}
}
