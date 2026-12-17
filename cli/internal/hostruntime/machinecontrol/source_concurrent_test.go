package machinecontrol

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

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
)

// Golden run 2026-12-17 (G-46 macOS, G-47 Windows, GROUP-presence Linux): a fresh daemon's runtime attachment minted
// its first credential (EnsureInitial, deterministic operation) while config sync, finding no credential yet, minted
// a recovery one (random operation) 57 ms later through its own Source. The second mint superseded the first, and
// the holder of the first got 401 machine_not_active 30 s later, for up to 28 minutes. Every Source on one state
// root now mints under one lock and uses what the other saved.
func TestSourcesOnOneStateRootMintOnce(t *testing.T) {
	now := time.Date(2026, 12, 17, 5, 26, 36, 0, time.UTC)
	root := filepath.Join(t.TempDir(), "runtime")
	const helperToken = "helper-identity-credential-012345678901234567890"
	var mints atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/helper-enrollments":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"helper_id": "hlp_1", "machine_id": "mch_1", "environment_id": "env_1", "credential": helperToken, "expires_at": time.Now().UTC().Add(24 * time.Hour)}})
		case "/v1/machine-control-credentials":
			n := mints.Add(1)
			if n == 1 {
				close(entered)
				<-release
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"credential": strings.Repeat(string(rune('a'+n)), 40), "expires_at": now.Add(time.Hour)}})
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
		source, err := NewSource(Config{ControlURL: server.URL, StateRoot: root, Transport: server.Client().Transport, Clock: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		return source
	}
	attachment, configSync := newSource(), newSource()
	first := make(chan string, 1)
	go func() {
		token, err := attachment.EnsureInitial(t.Context())
		if err != nil {
			t.Errorf("first mint: %v", err)
		}
		first <- token
	}()
	<-entered
	second := make(chan string, 1)
	go func() {
		token, err := configSync.Token(t.Context())
		if err != nil {
			t.Errorf("second caller: %v", err)
		}
		second <- token
	}()
	time.Sleep(200 * time.Millisecond) // the second caller is now waiting, or (before the fix) minting
	close(release)
	a, b := <-first, <-second
	if got := mints.Load(); got != 1 || a == "" || a != b {
		t.Fatalf("mints=%d, same credential=%v; want one mint shared by both Sources", got, a == b)
	}
}

// Config sync and the machine-events wait report a refused credential on every poll. Reporting the same credential
// again must not clear the recovery backoff, or a revoked machine mints every 30 s instead of backing off.
func TestRepeatedRejectionKeepsTheRecoveryBackoff(t *testing.T) {
	f := newRecoveryFixture(t, http.StatusCreated, time.Hour)
	*f.deny = true
	refused, err := f.source.Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.source.CredentialRejected(refused)
	if _, err := f.source.Token(t.Context()); err == nil {
		t.Fatal("a denied recovery returned a credential")
	}
	attempts := *f.initial
	f.source.CredentialRejected(refused)
	_, _ = f.source.Token(t.Context())
	if *f.initial != attempts {
		t.Fatalf("mints=%d after a repeated report, want %d (still inside the backoff)", *f.initial, attempts)
	}
}
