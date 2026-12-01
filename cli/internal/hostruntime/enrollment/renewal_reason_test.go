package enrollment

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/controlbackoff"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureSlog(t *testing.T) *lockedBuffer {
	t.Helper()
	buffer := &lockedBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buffer, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return buffer
}

func renewalStateRoot(t *testing.T) (string, *identity.Store) {
	t.Helper()
	root := t.TempDir()
	if err := makeEnrollmentStateRootPrivateForTest(root); err != nil {
		t.Fatal("protect enrollment test state root")
	}
	store, err := identity.Open(identity.Config{StateRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	return root, store
}

// G-32: a renewal failed locally and left renewal-backoff.json with nothing saying why it had started. Every attempt
// logs its reason, and a local failure its class, never the credential or the address.
func TestRenewalAttemptLogsReasonAndLocalFailureClass(t *testing.T) {
	logs := captureSlog(t)
	now := time.Now().UTC().Truncate(time.Second)
	root, store := renewalStateRoot(t)
	credential := "expired-helper-credential-012345678901234567890"
	if err := writeIdentity(root, RuntimeIdentity{Version: 1, HelperID: "hlp_1", MachineID: "machine_1", EnvironmentID: "env_1", Credential: credential, ExpiresAt: now.Add(-time.Hour), KeyID: store.Current().ID}); err != nil {
		t.Fatal(err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	source, err := NewRenewingTokenSource(RenewingTokenConfig{ControlURL: "https://127.0.0.1:1", StateRoot: root, Transport: transport, Timeout: 5 * time.Second, Clock: func() time.Time { return now }, OperationID: func() (string, error) { return "op_renew_reason", nil }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.Token(context.Background()); err == nil {
		t.Fatal("renewal unexpectedly succeeded")
	}
	output := logs.String()
	for _, want := range []string{`msg="identity renewal attempt"`, "reason=expiry", "after_backoff=false", "first_in_process=", `msg="identity renewal failed locally"`, "error_class=connect", "caller_canceled=false"} {
		if !strings.Contains(output, want) {
			t.Errorf("log lacks %q:\n%s", want, output)
		}
	}
	if strings.Contains(output, credential) || strings.Contains(output, "127.0.0.1") {
		t.Fatalf("log leaks the credential or address:\n%s", output)
	}
}

// A machine-registration.json that is missing or cannot be read says nothing about the generation: a credential that
// is not near expiry is used as is, with no renewal (one that was not due would only fail or load the server).
func TestUnreadableRegistrationDoesNotStartARenewal(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var renewals atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		renewals.Add(1)
		http.Error(w, "unexpected", http.StatusInternalServerError)
	}))
	defer server.Close()
	root, store := renewalStateRoot(t)
	if err := store.SaveRegistration(identity.Registration{ServerURL: server.URL, MachineID: "machine_1", EnvironmentID: "env_1", PublicKeyID: store.Current().ID, PublicIdentityKey: "public", InboxPath: filepath.Join(root, "inbox"), InstallationGeneration: 3, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	credential := "current-helper-credential-012345678901234567890"
	if err := writeIdentity(root, RuntimeIdentity{Version: 1, HelperID: "hlp_1", MachineID: "machine_1", EnvironmentID: "env_1", Credential: credential, ExpiresAt: now.Add(time.Hour), KeyID: store.Current().ID}); err != nil {
		t.Fatal(err)
	}
	if registeredGeneration(root) != 3 {
		t.Fatal("registration not stored")
	}
	if err := os.Remove(filepath.Join(root, "machine-registration.json")); err != nil {
		t.Fatal(err)
	}
	source, err := NewRenewingTokenSource(RenewingTokenConfig{ControlURL: server.URL, StateRoot: root, Transport: server.Client().Transport, Timeout: time.Second, Clock: func() time.Time { return now }, OperationID: func() (string, error) { return "op_renew_unread", nil }})
	if err != nil {
		t.Fatal(err)
	}
	if token, err := source.Token(context.Background()); err != nil || token != credential || renewals.Load() != 0 {
		t.Fatalf("token=%q err=%v renewals=%d", token, err, renewals.Load())
	}
}

type heldBackTransport struct{ calls atomic.Int32 }

func (t *heldBackTransport) RoundTrip(*http.Request) (*http.Response, error) {
	t.calls.Add(1)
	return nil, fmt.Errorf("held: %w", controlbackoff.ErrIdentityRejected)
}

// G-32 rehearsal 3: the machine was removed, another request's 401 opened controlbackoff's breaker, and every
// renewal was then refused locally by it. renewal.go counted each as a transient failure (renewal-backoff.json,
// failures=5, nothing reached the server). A held-back request is not a failed renewal: no backoff is written and
// the next attempt is not held by a renewal window of its own.
func TestRenewalHeldBackByControlBackoffIsNotARenewalFailure(t *testing.T) {
	logs := captureSlog(t)
	now := time.Now().UTC().Truncate(time.Second)
	root, store := renewalStateRoot(t)
	if err := writeIdentity(root, RuntimeIdentity{Version: 1, HelperID: "hlp_1", MachineID: "machine_1", EnvironmentID: "env_1", Credential: "expired-helper-credential-012345678901234567890", ExpiresAt: now.Add(-time.Hour), KeyID: store.Current().ID}); err != nil {
		t.Fatal(err)
	}
	transport := &heldBackTransport{}
	source, err := NewRenewingTokenSource(RenewingTokenConfig{ControlURL: "https://control.invalid", StateRoot: root, Transport: transport, Timeout: time.Second, Clock: func() time.Time { return now }, OperationID: func() (string, error) { return "op_renew_held_01", nil }})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := source.Token(context.Background()); err == nil {
			t.Fatal("held-back renewal unexpectedly succeeded")
		}
	}
	if _, err := os.Stat(filepath.Join(root, renewalBackoffFile)); !os.IsNotExist(err) {
		t.Fatalf("held-back request wrote %s (stat err %v)", renewalBackoffFile, err)
	}
	if transport.calls.Load() != 2 {
		t.Fatalf("second attempt was held by a renewal backoff: transport calls=%d", transport.calls.Load())
	}
	if !strings.Contains(logs.String(), "error_class=held_back") {
		t.Fatalf("log lacks error_class=held_back:\n%s", logs.String())
	}
}
