//go:build darwin || linux

package runtime

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/execprocess"
	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

type revokedPeerTestSessions struct{ session.Service }

func (revokedPeerTestSessions) Shutdown(context.Context) error { return nil }
func (revokedPeerTestSessions) List() []session.Snapshot       { return nil }

type revokedPeerTestExecutions struct{ execprocess.Service }

func (revokedPeerTestExecutions) ActiveSnapshots() []execprocess.Snapshot { return nil }

// A revoked machine whose endpoint certificate was not stored yet asks POST /v1/machine-peer-identity during
// worker feature-host construction and receives 401 machine_identity_invalid. Worker construction must stay up
// degraded (NeedsLogin) instead of failing fatally and triggering a host-child exit loop (S4_revoked, 2026-12-10).
func TestRevokedMachinePeerEnrollment401StartsFeatureHostDegraded(t *testing.T) {
	if os.Geteuid() == 0 {
		// config.go ignores PAPERBOAT_RUNTIME_STATE_ROOT for root (statedir.Privileged), so the fixture below would
		// not be read; the 401 rule is the same for every caller and the non-root run proves it.
		t.Skip("needs a caller that is not root")
	}
	root := shorttemp.Dir(t)
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(root, "state"), filepath.Join(root, "run")))
	t.Setenv("HOME", root)

	var peerPosts atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/machine-peer-identity" {
			peerPosts.Add(1)
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":"machine_identity_invalid","message":"Machine endpoint identity proof was rejected."}}`))
	}))
	defer server.Close()

	caFile := filepath.Join(root, "control-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	stateRoot := filepath.Join(root, "runtime-state")
	inboxDir := filepath.Join(root, "inbox")
	workspaceDir := filepath.Join(root, "workspace")
	for _, dir := range []string{stateRoot, inboxDir, workspaceDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	store, err := runtimeidentity.Open(runtimeidentity.Config{StateRoot: stateRoot})
	if err != nil {
		t.Fatal(err)
	}
	key := store.Current()
	identityRaw, err := json.Marshal(map[string]any{
		"version": 1, "helper_id": "hlp_1", "machine_id": "machine_1", "environment_id": "env_1",
		"credential": strings.Repeat("c", 40), "expires_at": time.Now().UTC().Add(time.Hour), "key_id": key.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateRoot, "runtime-identity.json"), identityRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveRegistration(runtimeidentity.Registration{
		AccountID: "acct_1", ServerURL: server.URL, MachineID: "machine_1", EnvironmentID: "env_1",
		PublicKeyID: key.ID, PublicIdentityKey: base64.RawURLEncoding.EncodeToString(key.Public()),
		InboxPath: inboxDir, InstallationGeneration: 1, UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PeerEndpoint(); err != nil {
		t.Fatal(err)
	}
	if _, err := writeAgentToken(filepath.Join(stateRoot, "agent", "token"), rand.Reader); err != nil {
		t.Fatal(err)
	}

	// The runtime attachment refuses port 0; take a free loopback port and release it for the host.
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := probe.Addr().String()
	probe.Close()
	env := map[string]string{
		"PAPERBOAT_RUNTIME_STATE_ROOT":     stateRoot,
		"PAPERBOAT_CONTROL_URL":            server.URL,
		"PAPERBOAT_CONTROL_CA_FILE":        caFile,
		"PAPERBOAT_WORKSPACE_ROOT":         workspaceDir,
		"PAPERBOAT_SHELL":                  "/bin/sh",
		"PAPERBOAT_RUNTIME_LISTEN_ADDRESS": listen,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	host, err := NewProductionFeatureHost(ctx, "test", func(k string) string { return env[k] }, revokedPeerTestSessions{}, revokedPeerTestExecutions{}, nil, nil, 1, nil)
	if err != nil {
		t.Fatalf("NewProductionFeatureHost failed on revoked peer enrollment 401: %v", err)
	}
	defer func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		if err := host.Shutdown(shutdownCtx); err != nil {
			t.Errorf("host.Shutdown: %v", err)
		}
	}()
	if peerPosts.Load() < 1 {
		t.Fatalf("expected at least 1 POST /v1/machine-peer-identity during worker construction, got %d", peerPosts.Load())
	}
}
