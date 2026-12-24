package main

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machinecontrol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/spf13/cobra"
)

// The authority delays DNS publication while the daemon keeps the lease (its deadline moves on) and the production CLI
// carrier observes the tunnel.
type delayedPublicationAuthority struct {
	mu        sync.Mutex
	lease     tunnellease.Lease
	ownerDone <-chan struct{}
	stops     int
}

func TestTemporaryManagedPublicationRetainsOwnerBeyondThirtySeconds(t *testing.T) {
	registry, err := tunnellease.NewRuntimeOwnerSessionRegistry(tunnellease.RuntimeOwnerSessionRegistryConfig{MachineID: "machine_cli", RuntimeDone: t.Context().Done()})
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()
	owners, err := tunnellease.NewOwnerSessionLeaseManager(tunnellease.OwnerSessionLeaseManagerConfig{MachineID: "machine_cli", ControlToken: "local_control", Registry: registry, RunContext: t.Context()})
	if err != nil {
		t.Fatal(err)
	}
	defer owners.Close()
	ownerHandler := &recordingOwnerLeaseHandler{next: owners}
	ownerServer := httptest.NewServer(ownerHandler)
	defer ownerServer.Close()
	ownerClient, err := tunnellease.NewLocalOwnerSessionClient(ownerServer.URL, "local_control", ownerServer.Client())
	if err != nil {
		t.Fatal(err)
	}
	origin := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer origin.Close()
	authority := &delayedPublicationAuthority{}
	publishAt := time.Now().Add(35 * time.Second)
	apiServer := newTemporaryCommandServer(t, func(r *http.Request, body map[string]any) (any, string, int) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/tunnels" {
			owner := requestLease(body)["owner_session_id"].(string)
			target := body["origin"].(map[string]any)
			deadline, err := time.Parse(time.RFC3339Nano, body["expires_at"].(string))
			if err != nil {
				t.Error(err)
			}
			now := time.Now().UTC()
			authority.lease = tunnellease.Lease{ID: "prv_publish", AccountID: "acct_cli", ActorID: "actor_cli", OwnerMachineID: "machine_cli", OwnerSessionID: owner, OwnerSessionKind: tunnellease.OwnerSessionLocalLease, Target: tunnellease.LeaseTarget{Scheme: target["scheme"].(string), Address: target["address"].(string)}, AccessMode: "public", Endpoint: "https://tunnel.example.test", EndpointState: "ready", State: "connecting", CreatedAt: now, LastRenewedAt: now, LeaseDeadline: now.Add(30 * time.Second), UserDeadline: &deadline, Generation: 1, ETag: `"ptv1:tunnel:cHJ2X3B1Ymxpc2g:1"`}
			ownerDone, err := registry.OwnerSessionDoneForTarget("acct_cli", "machine_cli", owner, tunnellease.OwnerSessionLocalLease, authority.lease.Target)
			if err != nil {
				t.Error(err)
			}
			authority.ownerDone = ownerDone
			return tunnellease.LeaseToAPI(authority.lease), authority.lease.ETag, http.StatusOK
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/tunnels/prv_publish" {
			authority.mu.Lock()
			defer authority.mu.Unlock()
			authority.lease.LastRenewedAt = time.Now().UTC()
			authority.lease.LeaseDeadline = authority.lease.LastRenewedAt.Add(30 * time.Second)
			if time.Now().After(publishAt) {
				authority.lease.State = "ready"
			}
			return tunnellease.LeaseToAPI(authority.lease), authority.lease.ETag, http.StatusOK
		}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/machines/machine_cli/events/wait" {
			// A ready lease's observer long-polls its machine's topics (ff03f92a4); no topic moves here.
			<-r.Context().Done()
			return nil, "", http.StatusServiceUnavailable
		}
		if r.Method == http.MethodDelete {
			authority.mu.Lock()
			authority.stops++
			authority.mu.Unlock()
			return nil, "", http.StatusNoContent
		}
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		return nil, "", http.StatusNotFound
	})
	plainServer := apiServer
	apiServer = httptest.NewTLSServer(plainServer.Config.Handler)
	plainServer.Close()
	defer apiServer.Close()
	auth := publicationMachineSource(t, apiServer.URL)
	carrier, err := tunnellease.NewLeaseObserverCarrier(tunnellease.LeaseObserverCarrierConfig{MachineAuth: auth})
	if err != nil {
		t.Fatal(err)
	}
	client := api.New(apiServer.URL, config.Credential{AccessToken: "client_token"}, apiServer.Client())
	deps := defaultTunnelDependencies()
	deps.client = func(*cobra.Command) (*api.Client, error) { return client, nil }
	deps.machineID = func() (string, error) { return "machine_cli", nil }
	deps.carrier = func(context.Context, tunnellease.LeaseTarget, string, string) (tunnellease.Carrier, error) {
		return carrier, nil
	}
	deps.owner = func() (*tunnellease.LocalOwnerSessionClient, error) { return ownerClient, nil }
	command := tunnelCobraCommandV1()
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	command.SetArgs([]string{origin.URL, "--background", "--ttl", "5m", "--json"})
	started := time.Now()
	err = command.ExecuteContext(context.WithValue(t.Context(), tunnelDependenciesKey{}, deps))
	authority.mu.Lock()
	stops, lease := authority.stops, authority.lease
	authority.mu.Unlock()
	if err != nil {
		t.Fatalf("legitimate pending publication stopped at %s: %v (stops=%d local_releases=%d)", time.Since(started), err, stops, ownerHandler.count(http.MethodDelete))
	}
	if stops != 0 || ownerHandler.count(http.MethodDelete) != 0 || lease.State != "ready" {
		t.Fatalf("publication lost ownership: stops=%d local_releases=%d state=%s", stops, ownerHandler.count(http.MethodDelete), lease.State)
	}
	select {
	case <-authority.ownerDone:
		t.Fatal("ready background owner was released")
	default:
	}
	if lease.UserDeadline == nil || time.Until(*lease.UserDeadline) > 5*time.Minute {
		t.Fatal("publication extended requested TTL")
	}
}

func publicationMachineSource(t *testing.T, controlURL string) *machinecontrol.Source {
	t.Helper()
	now := time.Now().UTC()
	root := filepath.Join(t.TempDir(), "identity")
	store, err := identity.Open(identity.Config{StateRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	key := store.Current()
	if err := store.SaveRegistration(identity.Registration{ServerURL: controlURL, MachineID: "machine_cli", EnvironmentID: "environment_cli", PublicKeyID: key.ID, PublicIdentityKey: base64.RawURLEncoding.EncodeToString(key.Public()), InboxPath: filepath.Join(root, "inbox"), InstallationGeneration: 1, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveMachineControl(identity.MachineControl{MachineID: "machine_cli", EnvironmentID: "environment_cli", InstallationGeneration: 1, Credential: strings.Repeat("c", 40), ExpiresAt: now.Add(time.Hour), KeyID: key.ID}); err != nil {
		t.Fatal(err)
	}
	source, err := machinecontrol.NewSource(machinecontrol.Config{ControlURL: controlURL, StateRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	return source
}
