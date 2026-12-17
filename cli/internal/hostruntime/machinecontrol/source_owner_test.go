package machinecontrol

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
)

// Pairing (EnsureInitial) and a host child part (Token) each have their own Source on one state root. Both find no
// credential at the same moment; a second mint supersedes the first one's credential, which the server then
// rejects (machine_not_active, golden 2026.12.17.1). Exactly one mint may happen and both get its credential.
func TestTwoSourcesOnOneStateRootMintOnce(t *testing.T) {
	now := time.Now().UTC()
	root := filepath.Join(t.TempDir(), "runtime")
	var mints atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/helper-enrollments":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"helper_id": "hlp_1", "machine_id": "mch_1", "environment_id": "env_1", "credential": strings.Repeat("h", 48), "expires_at": now.Add(24 * time.Hour)}})
		case "/v1/machine-control-credentials":
			n := mints.Add(1)
			// hold the first mint until a second arrives (or a short limit passes): both minters are in flight at once
			for deadline := time.Now().Add(300 * time.Millisecond); n == 1 && mints.Load() < 2 && time.Now().Before(deadline); {
				time.Sleep(5 * time.Millisecond)
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"credential": fmt.Sprintf("machine-control-credential-%02d-%s", n, strings.Repeat("c", 32)), "expires_at": now.Add(time.Hour)}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := enrollment.NewClient(server.Client().Transport, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Enroll(t.Context(), enrollment.Config{ControlURL: server.URL, StateRoot: root, EnrollmentCredential: strings.Repeat("e", 32)}); err != nil {
		t.Fatal(err)
	}
	store, err := identity.Open(identity.Config{StateRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	key := store.Current()
	if err := store.SaveRegistration(identity.Registration{ServerURL: server.URL, MachineID: "mch_1", EnvironmentID: "env_1", PublicKeyID: key.ID, PublicIdentityKey: base64.RawURLEncoding.EncodeToString(key.Public()), InboxPath: filepath.Join(root, "inbox"), InstallationGeneration: 1, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	newSource := func() *Source {
		source, err := NewSource(Config{ControlURL: server.URL, StateRoot: root, Transport: server.Client().Transport})
		if err != nil {
			t.Fatal(err)
		}
		return source
	}
	pairing, part := newSource(), newSource()
	var tokens [2]string
	var errs [2]error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); tokens[0], errs[0] = pairing.EnsureInitial(t.Context()) }()
	go func() { defer wg.Done(); tokens[1], errs[1] = part.Token(t.Context()) }()
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("pairing: %v; host child part: %v", errs[0], errs[1])
	}
	if got := mints.Load(); got != 1 || tokens[0] != tokens[1] {
		t.Fatalf("%d mints, pairing holds %q, the part holds %q: one of them is superseded", got, tokens[0], tokens[1])
	}
}
