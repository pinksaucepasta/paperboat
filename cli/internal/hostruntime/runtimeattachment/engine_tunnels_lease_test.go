package runtimeattachment

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hoststate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

// stillLeases renews every lease for another minute and accepts every end.
type stillLeases struct{}

func (stillLeases) RenewLease(context.Context, string, string) (tunnellease.LeaseTerm, error) {
	return tunnellease.LeaseTerm{Generation: 1, LeaseDeadline: time.Now().Add(time.Minute)}, nil
}
func (stillLeases) EndLease(context.Context, string, int64, string) error { return nil }

// testKeeper is the keeper of machine-test's temporary tunnels; owners, when set, receives its owner sessions.
func testKeeper(t *testing.T, owners **tunnellease.RuntimeOwnerSessionRegistry) *tunnellease.Keeper {
	t.Helper()
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	registry, err := tunnellease.NewRuntimeOwnerSessionRegistry(tunnellease.RuntimeOwnerSessionRegistryConfig{MachineID: "machine-test", RuntimeDone: done})
	if err != nil {
		t.Fatal(err)
	}
	keeper, err := tunnellease.NewKeeper(tunnellease.KeeperConfig{MachineID: "machine-test", InstallationGeneration: 1, BootID: "boot-1", OSBootID: "os-boot-1",
		Leases: stillLeases{}, Owners: registry, RunContext: ctx, Store: tunnellease.NewBackgroundStore(filepath.Join(t.TempDir(), "background.json"))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = keeper.Shutdown(context.Background())
		cancel()
		close(done)
	})
	if owners != nil {
		*owners = registry
	}
	return keeper
}

func leasedEngineTunnel(lease runtimewire.TunnelLease) engineTunnel {
	return engineTunnel{lease: &lease, routes: []hoststate.TunnelConfigRoute{{ID: "route-1", Protocol: "http", OriginScheme: "http", OriginAddress: "127.0.0.1:3000"}}}
}

// A temporary tunnel in the machine's list is served only while its owner runs here; a lasting one beside it always.
func TestEngineTunnelsServeATemporaryTunnelOnlyWhileItsOwnerRuns(t *testing.T) {
	var owners *tunnellease.RuntimeOwnerSessionRegistry
	engine := &EngineTunnels{Keeper: testKeeper(t, &owners)}
	engine.listed = map[string]engineTunnel{
		"lasting": {},
		"temporary": leasedEngineTunnel(runtimewire.TunnelLease{AccountID: "account-1", Generation: 1, OwnerSessionID: "owner-1",
			OwnerSessionKind: tunnellease.OwnerSessionLocalLease, LeaseDeadline: time.Now().Add(time.Minute)}),
	}
	engine.hold(t.Context())
	if !engine.Served("lasting") || engine.Served("temporary") {
		t.Fatalf("before the owner is here: lasting %v temporary %v", engine.Served("lasting"), engine.Served("temporary"))
	}
	if _, _, err := owners.RegisterMachineOwnerSession("machine-test", "owner-1", tunnellease.LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}); err != nil {
		t.Fatal(err)
	}
	engine.hold(t.Context())
	if !engine.Served("temporary") {
		t.Fatal("a temporary tunnel whose owner runs here is not served")
	}
	if err := owners.CloseMachineOwnerSession("machine-test", "owner-1"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, t.Context(), func() bool { engine.hold(t.Context()); return !engine.Served("temporary") })
}

// A route whose published service is gone or closed is not served, and comes back with it; its temporary tunnel is held on.
func TestEngineTunnelsDropClosedRoutes(t *testing.T) {
	var owners *tunnellease.RuntimeOwnerSessionRegistry
	engine := &EngineTunnels{Keeper: testKeeper(t, &owners)}
	if _, _, err := owners.RegisterMachineOwnerSession("machine-test", "owner-1", tunnellease.LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}); err != nil {
		t.Fatal(err)
	}
	tunnel := leasedEngineTunnel(runtimewire.TunnelLease{AccountID: "account-1", Generation: 1, OwnerSessionID: "owner-1",
		OwnerSessionKind: tunnellease.OwnerSessionLocalLease, LeaseDeadline: time.Now().Add(time.Minute)})
	for _, closed := range [][]string{nil, {"route-1"}, nil} {
		tunnel.closed = closed
		engine.listed = map[string]engineTunnel{"temporary": tunnel}
		engine.hold(t.Context())
		if routes := len(engine.tunnels["temporary"].routes); !engine.Served("temporary") || routes != 1-len(closed) {
			t.Fatalf("closed %v: served %v with %d routes", closed, engine.Served("temporary"), routes)
		}
	}
}

type refusingProber struct{}

func (refusingProber) ProbeOrigin(context.Context, hoststate.TunnelConfigRoute) error {
	return errors.New("connect refused")
}

// An on-demand tunnel is served only after its app was asked, and a dead app is reported before that.
func TestEngineTunnelsAskAnOnDemandAppBeforeServingIt(t *testing.T) {
	reported := make(chan string, 4)
	service := newRuntimeAttachmentTestService(t, roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == runtimewire.HostTunnelOriginHealthPath {
			body, _ := io.ReadAll(request.Body)
			reported <- string(body)
		}
		return &http.Response{StatusCode: http.StatusNoContent, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
	}))
	engine := &EngineTunnels{Service: service, Prober: refusingProber{}, Keeper: testKeeper(t, nil), wake: make(chan struct{}, 1)}
	engine.listed = map[string]engineTunnel{"on-demand": leasedEngineTunnel(runtimewire.TunnelLease{AccountID: "account-1", Generation: 1,
		OwnerSessionID: "owner-1", OwnerSessionKind: tunnellease.OwnerSessionLazyRuntime, LeaseDeadline: time.Now().Add(time.Minute),
		Lazy: &runtimewire.LazyBinding{PolicyID: "policy-1", PolicyGeneration: 1, InstallationGeneration: 1, BootID: "boot-1"}})}
	engine.hold(t.Context())
	if engine.Served("on-demand") {
		t.Fatal("served before its app was asked")
	}
	select {
	case <-engine.wake:
	case <-time.After(5 * time.Second):
		t.Fatal("the answer about the app never woke the engine")
	}
	select {
	case body := <-reported:
		if !strings.Contains(body, `"unreachable"`) {
			t.Fatalf("report = %s", body)
		}
	default:
		t.Fatal("a dead app was not reported before the tunnel is served")
	}
	engine.hold(t.Context())
	if !engine.Served("on-demand") {
		t.Fatal("not served after its app was asked")
	}
}

// A route is restarted when who may open its tunnel changes, so the new access mode reaches the running tunnel.
func TestEngineTunnelRouteRestartsWhenAccessChanges(t *testing.T) {
	route := hoststate.TunnelConfigRoute{ID: "route-1"}
	public, private := engineTunnel{}, engineTunnel{restricted: true}
	if reflect.DeepEqual(public.routeConfig(route), private.routeConfig(route)) {
		t.Fatal("a changed access mode leaves the running route as it was")
	}
}

// Between fetching the list and holding it, a temporary tunnel is not served: its owner was not asked yet.
func TestEngineTunnelsNeverServeAFetchedTemporaryTunnelBeforeItIsHeld(t *testing.T) {
	list := []runtimewire.EngineTunnel{}
	for _, id := range []string{"tunnel_lasting", "tunnel_temporary"} {
		payload := fmt.Sprintf(`{"schema":"paperboat.tunnel/v1","kind":"tunnel_config_snapshot","tunnel_id":%q,"generation":1,"name":"engine","desired_state":"active","access_mode":"public","stable_endpoint":"https://brave-blue-beacon-0421.tunnel.example.test","stable_endpoint_id":"endpoint_123e4567-e89b-42d3-a456-426614174000","expires_at":null,"routes":[]}`, id)
		snapshot, err := hoststate.NewConfigSnapshot(id, 1, []byte(payload))
		if err != nil {
			t.Fatal(err)
		}
		list = append(list, runtimewire.EngineTunnel{TunnelID: id, EdgeNodeIDs: []string{"edge-test"}, ConfigGeneration: 1, ConfigContentHash: snapshot.ContentHash, Snapshot: json.RawMessage(snapshot.Payload)})
	}
	list[1].Lease = &runtimewire.TunnelLease{AccountID: "account-1", Generation: 1, OwnerSessionID: "owner-1", OwnerSessionKind: tunnellease.OwnerSessionLocalLease, LeaseDeadline: time.Now().Add(time.Minute)}
	body, err := json.Marshal(map[string]any{"data": map[string]any{"tunnels": list}})
	if err != nil {
		t.Fatal(err)
	}
	service := newRuntimeAttachmentTestService(t, roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
	}))
	engine := &EngineTunnels{Service: service, Keeper: testKeeper(t, nil)}
	if !engine.refresh(t.Context(), true) {
		t.Fatal("the list was not fetched")
	}
	if engine.Served("tunnel_temporary") {
		t.Fatal("a temporary tunnel was served before anybody asked whether its owner runs here")
	}
	engine.hold(t.Context())
	if !engine.Served("tunnel_lasting") || engine.Served("tunnel_temporary") {
		t.Fatalf("after hold: lasting %v temporary %v", engine.Served("tunnel_lasting"), engine.Served("tunnel_temporary"))
	}
}
