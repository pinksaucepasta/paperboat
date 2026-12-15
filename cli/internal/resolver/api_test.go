package resolver

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/telemetry"
)

type resolverEventSink struct{ events []telemetry.Event }

func (s *resolverEventSink) Record(e telemetry.Event) { s.events = append(s.events, e) }

type fakeClient struct {
	machines          []api.UserMachine
	machinesErr       error
	connectSeq        []api.ConnectionDescriptor
	statusSeq         []api.ConnectionDescriptor
	createCWD         string
	connectN          int
	statusN           int
	connectSessionIDs []string
	statusSessionIDs  []string
	connectErr        error // answered by every descriptor request when set
}

func terminalHost(id, name, state string) api.UserMachine {
	available := api.MachineCapability{Configured: true, Observed: true}
	return api.UserMachine{ID: id, Alias: name, State: state, Online: state == "online", Capabilities: api.MachineCapabilities{TerminalHost: available}}
}

func (f *fakeClient) ListUserMachines(context.Context) ([]api.UserMachine, error) {
	return f.machines, f.machinesErr
}

func (f *fakeClient) nextConnect() (api.ConnectionDescriptor, error) {
	i := f.connectN
	if i >= len(f.connectSeq) {
		i = len(f.connectSeq) - 1
	}
	f.connectN++
	return f.connectSeq[i], nil
}

func (f *fakeClient) nextStatus() (api.ConnectionDescriptor, error) {
	i := f.statusN
	if i >= len(f.statusSeq) {
		i = len(f.statusSeq) - 1
	}
	f.statusN++
	return f.statusSeq[i], nil
}

func (f *fakeClient) UserMachineConnectionDescriptor(context.Context, string) (api.ConnectionDescriptor, error) {
	if f.connectErr != nil {
		return api.ConnectionDescriptor{}, f.connectErr
	}
	return f.nextConnect()
}

func (f *fakeClient) UserMachineConnectionReadiness(context.Context, string) (api.ConnectionDescriptor, error) {
	return f.nextStatus()
}

func (f *fakeClient) UserMachineConnectionDescriptorForSession(_ context.Context, _ string, terminalSessionID string) (api.ConnectionDescriptor, error) {
	f.connectSessionIDs = append(f.connectSessionIDs, terminalSessionID)
	return f.nextConnect()
}

func (f *fakeClient) UserMachineConnectionReadinessForSession(_ context.Context, _ string, terminalSessionID string) (api.ConnectionDescriptor, error) {
	f.statusSessionIDs = append(f.statusSessionIDs, terminalSessionID)
	return f.nextStatus()
}

func (f *fakeClient) UserMachineConnectionDescriptorWithSessionCreate(_ context.Context, machineID, name, idempotencyKey, cwd string) (api.ConnectionDescriptor, api.TerminalSession, error) {
	f.createCWD = cwd
	f.connectSessionIDs = append(f.connectSessionIDs, idempotencyKey)
	if f.connectErr != nil {
		return api.ConnectionDescriptor{}, api.TerminalSession{}, f.connectErr
	}
	descriptor, err := f.nextConnect()
	if err != nil {
		return api.ConnectionDescriptor{}, api.TerminalSession{}, err
	}
	return descriptor, api.TerminalSession{ID: "umts_1", Name: name}, nil
}

func newTestResolver(fc *fakeClient) *APIResolver {
	cfg := &config.Config{}
	cfg.ServerURL = "https://api.paperboat.test"
	cfg.Connect.ReadyTimeoutSeconds = 30
	cfg.Connect.PollIntervalSeconds = 1
	r := NewAPIResolver(fc, cfg)
	r.sleep = func(context.Context, time.Duration) error { return nil } // no real waiting
	return r
}

func TestFindTargetUsesMachineCatalog(t *testing.T) {
	fc := &fakeClient{
		machines: []api.UserMachine{terminalHost("um_1", "studio-mac", "online")},
	}
	target, err := newTestResolver(fc).findTarget(context.Background(), "um_1")
	if err != nil {
		t.Fatal(err)
	}
	if target.kind != targetUserMachine || target.id != "um_1" {
		t.Fatalf("target = %+v", target)
	}
}

func readyTerminal() *api.Terminal {
	return &api.Terminal{
		Protocol:  "paperboat.terminal.v1",
		SessionID: "terminal_00000000-0000-4000-8000-000000000001",
		Endpoints: api.TerminalEndpoints{QUIC: "quic://edge.paperboat.test:443", WSS: "wss://edge.paperboat.test/v1/runtime"},
		Auth:      api.AuthMaterial{Method: "websocket_ticket", Ticket: "pct_1", ExpiresAt: time.Now().Add(time.Hour), Scopes: []string{"terminal:operate"}},
		CWD:       "/workspace",
	}
}

func TestValidateReadyAcceptsEnvironmentTerminalBearer(t *testing.T) {
	terminal := readyTerminal()
	terminal.Endpoints = api.TerminalEndpoints{QUIC: "quic://machine.example:443", WSS: "wss://machine.example/v1/runtime"}
	terminal.Auth = api.AuthMaterial{Method: "bearer", Token: "helper-token", ExpiresAt: time.Now().Add(time.Minute), Scopes: []string{"terminal:operate"}}
	response := readyUserMachineResponse(terminal)
	response.ExpiresAt = time.Now().Add(2 * time.Minute)
	response.Terminal.Auth.ExpiresAt = time.Now().Add(time.Minute)
	response.FileTransfer.Endpoint = "https://machine.example/v1/file-transfers"
	response.FileTransfer.Auth.ExpiresAt = time.Now().Add(time.Minute)
	if _, err := newTestResolver(&fakeClient{}).validateDescriptor(response, target{kind: targetUserMachine, id: "um_1"}); err != nil {
		t.Fatal(err)
	}
}

func readyUserMachineResponse(term *api.Terminal) api.ConnectionDescriptor {
	expires := time.Now().Add(time.Hour)
	term.Auth.ExpiresAt = expires.Add(-time.Minute)
	return api.ConnectionDescriptor{Issuer: "https://api.paperboat.test", Connectable: true, ExpiresAt: expires, Environment: api.Environment{ID: "env_um_1", Kind: "machine", ResourceID: "um_1", Alias: "app", State: "online", Root: "/Users/paperboat"}, Terminal: term, FileTransfer: readyFileTransfer(expires)}
}

func readyFileTransfer(expires time.Time) *api.FileTransfer {
	return &api.FileTransfer{Endpoint: "https://edge.paperboat.test/v1/file-transfers", Auth: api.AuthMaterial{Method: "bearer", Token: "file-token", ExpiresAt: expires.Add(-time.Minute), Scopes: []string{"file:transfer"}}, Policy: api.FileTransferPolicy{Revision: "file-transfer-v1", AutomaticMaxBatchBytes: api.AutomaticTransferLimit, MaxBatchFiles: 10, MaxConcurrentTransfers: 2, RetentionSeconds: 604800, DeliveryTimeoutSeconds: 600, MaxPendingSpoolBytes: api.AutomaticTransferLimit}}
}

func TestValidateFileTransferRequiresExactRouteScopeAndPolicy(t *testing.T) {
	expires := time.Now().Add(time.Hour)
	transfer := &api.FileTransfer{
		Endpoint: "https://edge.paperboat.test/v1/file-transfers",
		Auth:     api.AuthMaterial{Method: "bearer", Token: "transfer-token", ExpiresAt: expires.Add(-time.Minute), Scopes: []string{"file:transfer"}},
		Policy:   api.FileTransferPolicy{Revision: "file-transfer-v1", AutomaticMaxBatchBytes: api.AutomaticTransferLimit, MaxBatchFiles: 10, MaxConcurrentTransfers: 2, RetentionSeconds: 604800, DeliveryTimeoutSeconds: 600, MaxPendingSpoolBytes: api.AutomaticTransferLimit},
	}
	terminalURL, _ := secureEndpoint("wss://edge.paperboat.test/v1/runtime", "wss")
	r := newTestResolver(&fakeClient{})
	if err := r.validateFileTransfer(transfer, terminalURL, expires); err != nil {
		t.Fatal(err)
	}
	bad := *transfer
	bad.Auth = transfer.Auth
	bad.Auth.Scopes = []string{"file:stage"}
	if err := r.validateFileTransfer(&bad, terminalURL, expires); err == nil {
		t.Fatal("accepted legacy scope")
	}
	bad = *transfer
	bad.Endpoint = "https://other.paperboat.test/v1/file-transfers"
	if err := r.validateFileTransfer(&bad, terminalURL, expires); err == nil {
		t.Fatal("accepted mismatched route")
	}
	bad = *transfer
	bad.Policy = transfer.Policy
	bad.Policy.MaxBatchFiles = 10_001
	if err := r.validateFileTransfer(&bad, terminalURL, expires); err == nil {
		t.Fatal("accepted policy outside bounds")
	}
	// The server's Automatic policy: one batch bound of 2,000,000,000 bytes and a spool that holds it.
	automatic := *transfer
	automatic.Policy = api.FileTransferPolicy{Revision: "file-transfer-v2", AutomaticMaxBatchBytes: api.AutomaticTransferLimit, MaxBatchFiles: 10, MaxConcurrentTransfers: 2, RetentionSeconds: 604800, DeliveryTimeoutSeconds: 600, MaxPendingSpoolBytes: api.AutomaticTransferLimit}
	if err := r.validateFileTransfer(&automatic, terminalURL, expires); err != nil {
		t.Fatalf("automatic policy refused: %v", err)
	}
	automatic.Policy.AutomaticMaxBatchBytes = api.AutomaticTransferLimit + 1
	if err := r.validateFileTransfer(&automatic, terminalURL, expires); err == nil {
		t.Fatal("accepted an automatic bound over 2,000,000,000")
	}
}

func routeOnlyTerminal() *api.Terminal {
	return &api.Terminal{
		Protocol:  "paperboat.terminal.v1",
		SessionID: "terminal_00000000-0000-4000-8000-000000000001",
		Endpoints: api.TerminalEndpoints{QUIC: "quic://edge.paperboat.test:443", WSS: "wss://edge.paperboat.test/v1/runtime"},
		CWD:       "/workspace",
	}
}

func TestResolveImmediatelyConnectable(t *testing.T) {
	fc := &fakeClient{
		machines:   []api.UserMachine{terminalHost("um_1", "My App", "online")},
		connectSeq: []api.ConnectionDescriptor{readyUserMachineResponse(readyTerminal())},
	}
	r := newTestResolver(fc)

	info, err := r.Resolve(context.Background(), ConnectRequest{Machine: "my app"}) // case-insensitive name
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if info.Local || info.Terminal == nil || info.Terminal.WSSEndpoint != "wss://edge.paperboat.test/v1/runtime" {
		t.Fatalf("info = %+v", info)
	}
	if info.Machine != "My App" {
		t.Fatalf("machine = %q", info.Machine)
	}
}

func TestResolveRecordsMetadataOnlyConnectResult(t *testing.T) {
	fc := &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "app", "online")}, connectSeq: []api.ConnectionDescriptor{readyUserMachineResponse(readyTerminal())}}
	r := newTestResolver(fc)
	sink := &resolverEventSink{}
	times := []time.Time{time.Unix(20, 0), time.Unix(20, 15_000_000)}
	r.Telemetry = sink
	r.Now = func() time.Time { v := times[0]; times = times[1:]; return v }
	if _, err := r.Resolve(context.Background(), ConnectRequest{Machine: "app"}); err != nil {
		t.Fatal(err)
	}
	if len(sink.events) != 1 {
		t.Fatalf("events = %+v", sink.events)
	}
	e := sink.events[0]
	if e.Name != "connect.result" || e.Outcome != "success" || e.MachineID != "um_1" || e.EnvironmentID != "env_um_1" || e.LatencyMS != 15 {
		t.Fatalf("event = %+v", e)
	}
}

func TestResolveMatchesByID(t *testing.T) {
	fc := &fakeClient{
		machines:   []api.UserMachine{terminalHost("um_1", "app", "online")},
		connectSeq: []api.ConnectionDescriptor{readyUserMachineResponse(readyTerminal())},
	}
	r := newTestResolver(fc)
	if _, err := r.Resolve(context.Background(), ConnectRequest{Machine: "um_1"}); err != nil {
		t.Fatalf("Resolve by id: %v", err)
	}
}

func TestResolveUserMachineByAlias(t *testing.T) {
	term := readyTerminal()
	term.Endpoints = api.TerminalEndpoints{QUIC: "quic://edge.paperboat.test:443", WSS: "wss://edge.paperboat.test/v1/runtime"}
	fc := &fakeClient{
		machines:   []api.UserMachine{terminalHost("um_1", "studio-mac", "online")},
		connectSeq: []api.ConnectionDescriptor{readyUserMachineResponse(term)},
	}
	info, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "studio-mac"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if info.TargetKind != targetUserMachine || info.MachineID != "um_1" || info.Machine != "studio-mac" || info.MachineState != "online" {
		t.Fatalf("info = %+v", info)
	}
}

func TestResolveUserMachineRevocationStopsWithoutPolling(t *testing.T) {
	fc := &fakeClient{
		machines:   []api.UserMachine{terminalHost("um_1", "studio-mac", "disconnected")},
		connectSeq: []api.ConnectionDescriptor{{Environment: api.Environment{ResourceID: "um_1", State: "disconnected"}, Status: "machine_revoked", Reason: "access_revoked"}},
	}
	_, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "studio-mac"})
	var apiErr *api.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "machine_revoked" {
		t.Fatalf("err=%v", err)
	}
	if fc.statusN != 0 {
		t.Fatalf("revoked target polled status %d times", fc.statusN)
	}
}

func TestResolveRejectsUserMachineDescriptorForDifferentMachine(t *testing.T) {
	term := readyTerminal()
	term.Endpoints = api.TerminalEndpoints{QUIC: "quic://edge.paperboat.test:443", WSS: "wss://edge.paperboat.test/v1/runtime"}
	response := readyUserMachineResponse(term)
	response.Environment.ResourceID = "um_other"
	fc := &fakeClient{
		machines:   []api.UserMachine{terminalHost("um_1", "studio-mac", "online")},
		connectSeq: []api.ConnectionDescriptor{response},
	}
	_, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "um_1"})
	if err == nil || !strings.Contains(err.Error(), "wrong machine") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveUserMachineRebrokersAfterReadiness(t *testing.T) {
	term := readyTerminal()
	term.Endpoints = api.TerminalEndpoints{QUIC: "quic://edge.paperboat.test:443", WSS: "wss://edge.paperboat.test/v1/runtime"}
	fc := &fakeClient{
		machines: []api.UserMachine{terminalHost("um_1", "studio-mac", "online")},
		connectSeq: []api.ConnectionDescriptor{
			{Environment: api.Environment{ResourceID: "um_1"}, Connectable: false, Status: "connector_connecting"},
			readyUserMachineResponse(term),
		},
		statusSeq: []api.ConnectionDescriptor{{Environment: api.Environment{ResourceID: "um_1"}, Connectable: true}},
	}
	info, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "um_1"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if info.Terminal == nil || fc.connectN != 2 || fc.statusN != 1 {
		t.Fatalf("info=%+v connect=%d status=%d", info, fc.connectN, fc.statusN)
	}
}

func TestResolveKeepsSelectedUserMachineSessionThroughReadinessPolling(t *testing.T) {
	term := readyTerminal()
	term.Endpoints = api.TerminalEndpoints{QUIC: "quic://edge.paperboat.test:443", WSS: "wss://edge.paperboat.test/v1/runtime"}
	fc := &fakeClient{
		machines: []api.UserMachine{terminalHost("um_1", "studio-mac", "online")},
		connectSeq: []api.ConnectionDescriptor{
			{Environment: api.Environment{ResourceID: "um_1"}, Connectable: false, Status: "connector_connecting"},
			readyUserMachineResponse(term),
		},
		statusSeq: []api.ConnectionDescriptor{{Environment: api.Environment{ResourceID: "um_1"}, Connectable: true}},
	}
	if _, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "um_1", TerminalSessionID: "pts_api"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fc.connectSessionIDs, ","); got != "pts_api,pts_api" {
		t.Fatalf("machine connect session IDs = %q", got)
	}
	if got := strings.Join(fc.statusSessionIDs, ","); got != "pts_api" {
		t.Fatalf("machine status session IDs = %q", got)
	}
}

func TestResolvePollsUntilReady(t *testing.T) {
	fc := &fakeClient{
		machines:   []api.UserMachine{terminalHost("um_1", "app", "online")},
		connectSeq: []api.ConnectionDescriptor{{Connectable: false, Status: "starting", Reason: "machine_start_queued"}},
		statusSeq: []api.ConnectionDescriptor{
			{Connectable: false, Status: "starting"},
			{Connectable: false, Status: "starting"},
			readyUserMachineResponse(readyTerminal()),
		},
	}
	r := newTestResolver(fc)
	info, err := r.Resolve(context.Background(), ConnectRequest{Machine: "app"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if info.Terminal == nil || info.Terminal.WSSEndpoint != "wss://edge.paperboat.test/v1/runtime" {
		t.Fatalf("info = %+v", info)
	}
	if fc.statusN < 3 {
		t.Fatalf("expected >=3 status polls, got %d", fc.statusN)
	}
}

func TestResolveRebrokersWhenStatusLacksTerminalDescriptor(t *testing.T) {
	fc := &fakeClient{
		machines: []api.UserMachine{terminalHost("um_1", "app", "online")},
		connectSeq: []api.ConnectionDescriptor{
			{Connectable: false, Status: "starting"},  // initial cli-connect
			readyUserMachineResponse(readyTerminal()), // re-broker after ready
		},
		statusSeq: []api.ConnectionDescriptor{{Connectable: true, Terminal: nil}}, // ready but no routing detail
	}
	r := newTestResolver(fc)
	info, err := r.Resolve(context.Background(), ConnectRequest{Machine: "app"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if info.Terminal == nil || info.Terminal.Auth.Ticket != "pct_1" {
		t.Fatalf("expected re-broker terminal, got %+v", info.Terminal)
	}
	if fc.connectN != 2 {
		t.Fatalf("expected 2 machine descriptor calls (initial + re-broker), got %d", fc.connectN)
	}
}

func TestResolveKeepsSelectedSessionThroughReadinessPollingAndRebroker(t *testing.T) {
	fc := &fakeClient{
		machines: []api.UserMachine{terminalHost("um_1", "app", "online")},
		connectSeq: []api.ConnectionDescriptor{
			{Connectable: false, Status: "starting"},
			readyUserMachineResponse(readyTerminal()),
		},
		statusSeq: []api.ConnectionDescriptor{{Connectable: true, Terminal: nil}},
	}
	if _, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "app", TerminalSessionID: "pts_api"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fc.connectSessionIDs, ","); got != "pts_api,pts_api" {
		t.Fatalf("cli-connect session IDs = %q, want pts_api,pts_api", got)
	}
	if got := strings.Join(fc.statusSessionIDs, ","); got != "pts_api" {
		t.Fatalf("status session IDs = %q, want pts_api", got)
	}
}

func TestResolveKeepsPollingWhenRebrokerRegressesToNotReady(t *testing.T) {
	fc := &fakeClient{
		machines: []api.UserMachine{terminalHost("um_1", "app", "online")},
		connectSeq: []api.ConnectionDescriptor{
			{Connectable: false, Status: "starting"},
			{Connectable: false, Status: "reconciling"},
			readyUserMachineResponse(readyTerminal()),
		},
		statusSeq: []api.ConnectionDescriptor{
			{Connectable: true, Terminal: nil},
			{Connectable: true, Terminal: nil},
		},
	}
	r := newTestResolver(fc)
	info, err := r.Resolve(context.Background(), ConnectRequest{Machine: "app"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if info.Terminal == nil || info.Terminal.Auth.Ticket != "pct_1" {
		t.Fatalf("expected final re-brokered terminal, got %+v", info.Terminal)
	}
	if fc.connectN != 3 || fc.statusN != 2 {
		t.Fatalf("connect calls = %d, status calls = %d", fc.connectN, fc.statusN)
	}
}

func TestResolveRebrokersWhenStatusLacksAuthMaterial(t *testing.T) {
	fc := &fakeClient{
		machines: []api.UserMachine{terminalHost("um_1", "app", "online")},
		connectSeq: []api.ConnectionDescriptor{
			{Connectable: false, Status: "starting"},  // initial cli-connect
			readyUserMachineResponse(readyTerminal()), // re-broker after route-only status
		},
		statusSeq: []api.ConnectionDescriptor{{Connectable: true, Terminal: routeOnlyTerminal()}},
	}
	r := newTestResolver(fc)
	info, err := r.Resolve(context.Background(), ConnectRequest{Machine: "app"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if info.Terminal == nil || info.Terminal.Auth.Ticket != "pct_1" {
		t.Fatalf("expected re-brokered auth material, got %+v", info.Terminal)
	}
	if fc.connectN != 2 {
		t.Fatalf("expected 2 machine descriptor calls (initial + re-broker), got %d", fc.connectN)
	}
}

func TestResolveKeepsPollingWhenRebrokerIsStillStarting(t *testing.T) {
	fc := &fakeClient{
		machines: []api.UserMachine{terminalHost("um_1", "app", "online")},
		connectSeq: []api.ConnectionDescriptor{
			{Connectable: false, Status: "starting"},
			{Connectable: false, Status: "Paperboat_starting", Reason: "Paperboat_unhealthy"},
			readyUserMachineResponse(readyTerminal()),
		},
		statusSeq: []api.ConnectionDescriptor{
			{Connectable: true, Terminal: routeOnlyTerminal()},
			readyUserMachineResponse(readyTerminal()),
		},
	}
	r := newTestResolver(fc)
	info, err := r.Resolve(context.Background(), ConnectRequest{Machine: "app"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if info.Terminal == nil || info.Terminal.Auth.Ticket != "pct_1" {
		t.Fatalf("terminal = %+v", info.Terminal)
	}
	if fc.connectN != 2 || fc.statusN != 2 {
		t.Fatalf("connect calls=%d status calls=%d, want 2/2", fc.connectN, fc.statusN)
	}
}

func TestResolveMachineNotFound(t *testing.T) {
	fc := &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "app", "online")}}
	r := newTestResolver(fc)
	_, err := r.Resolve(context.Background(), ConnectRequest{Machine: "nope"})
	if !errors.Is(err, ErrMachineNotFound) {
		t.Fatalf("err = %v, want ErrMachineNotFound", err)
	}
}

func TestResolveRejectsAmbiguousMachineName(t *testing.T) {
	fc := &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "app", "online"), terminalHost("um_2", "APP", "online")}}
	r := newTestResolver(fc)
	_, err := r.Resolve(context.Background(), ConnectRequest{Machine: "App"})
	if !errors.Is(err, ErrMachineAmbiguous) || !strings.Contains(err.Error(), "um_1, um_2") {
		t.Fatalf("err = %v, want ambiguity with both IDs", err)
	}
}

func TestResolveAcceptsDistinctEnvironmentIdentity(t *testing.T) {
	response := readyUserMachineResponse(readyTerminal())
	response.Environment.ID = "env_other"
	fc := &fakeClient{
		machines:   []api.UserMachine{terminalHost("um_1", "app", "online")},
		connectSeq: []api.ConnectionDescriptor{response},
	}
	if _, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "app"}); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
}

func TestResolveRejectsEnvironmentOwnedByAnotherMachine(t *testing.T) {
	response := readyUserMachineResponse(readyTerminal())
	response.Environment.ResourceID = "um_other"
	fc := &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "app", "online")}, connectSeq: []api.ConnectionDescriptor{response}}
	_, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "app"})
	if err == nil || !strings.Contains(err.Error(), "wrong machine") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveRejectsNonWSSTerminal(t *testing.T) {
	term := readyTerminal()
	term.Endpoints.WSS = "https://route.example"
	response := readyUserMachineResponse(term)
	fc := &fakeClient{
		machines:   []api.UserMachine{terminalHost("um_1", "app", "online")},
		connectSeq: []api.ConnectionDescriptor{response},
	}
	_, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "app"})
	if err == nil || !strings.Contains(err.Error(), "WebSocket endpoint") {
		t.Fatalf("err = %v, want wss validation", err)
	}
}

func TestResolveEnforcesConfiguredRouteHostPolicy(t *testing.T) {
	term := readyTerminal()
	fc := &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "app", "online")}, connectSeq: []api.ConnectionDescriptor{readyUserMachineResponse(term)}}
	cfg := &config.Config{}
	cfg.ServerURL = "https://api.paperboat.test"
	cfg.Connect.ReadyTimeoutSeconds = 30
	cfg.Connect.PollIntervalSeconds = 1
	cfg.Connect.AllowedRouteHosts = []string{"relay.example.com"}
	r := NewAPIResolver(fc, cfg)
	_, err := r.Resolve(context.Background(), ConnectRequest{Machine: "app"})
	if err == nil || !strings.Contains(err.Error(), "host is not allowed") {
		t.Fatalf("err = %v, want host policy rejection", err)
	}
}

func TestResolveRejectsUnexpectedIssuer(t *testing.T) {
	response := readyUserMachineResponse(readyTerminal())
	response.Issuer = "https://evil.example"
	fc := &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "app", "online")}, connectSeq: []api.ConnectionDescriptor{response}}
	_, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "app"})
	if err == nil || !strings.Contains(err.Error(), "unexpected issuer") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveRejectsInvalidFileTransferDescriptor(t *testing.T) {
	response := readyUserMachineResponse(readyTerminal())
	response.FileTransfer.Auth.Scopes = []string{"terminal:operate"}
	fc := &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "app", "online")}, connectSeq: []api.ConnectionDescriptor{response}}
	_, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "app"})
	if err == nil || !strings.Contains(err.Error(), "file transfer descriptor") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveAcceptsTerminalOperationWithoutFileTransfer(t *testing.T) {
	response := readyUserMachineResponse(readyTerminal())
	response.FileTransfer = nil
	fc := &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "app", "online")}, connectSeq: []api.ConnectionDescriptor{response}}
	if _, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "app"}); err != nil {
		t.Fatalf("terminal-only operation rejected: %v", err)
	}
}

func TestResolveRejectsPresentIncompleteFileTransfer(t *testing.T) {
	response := readyUserMachineResponse(readyTerminal())
	response.FileTransfer = &api.FileTransfer{}
	fc := &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "app", "online")}, connectSeq: []api.ConnectionDescriptor{response}}
	if _, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "app"}); err == nil {
		t.Fatal("accepted present incomplete file transfer authority")
	}
}

func TestResolveAcceptsFrozenTerminalWithoutHTTPBaseURL(t *testing.T) {
	term := readyTerminal()
	term.Endpoints = api.TerminalEndpoints{QUIC: "quic://edge.paperboat.test:443", WSS: "wss://edge.paperboat.test/v1/runtime"}
	response := readyUserMachineResponse(term)
	fc := &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "app", "online")}, connectSeq: []api.ConnectionDescriptor{response}}
	if _, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "app"}); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
}

// A machine's descriptor names no edge endpoint (its streams are native); its in-terminal upload endpoint names the
// destination machine, and one naming another host is refused.
func TestResolveAcceptsNativeTerminalWithoutEdgeEndpoints(t *testing.T) {
	native := func(fileHost string) api.ConnectionDescriptor {
		term := readyTerminal()
		term.Endpoints = api.TerminalEndpoints{}
		response := readyUserMachineResponse(term)
		response.FileTransfer.DestinationMachineID = "um_1"
		response.FileTransfer.Endpoint = "https://" + fileHost + "/v1/file-transfers"
		return response
	}
	fc := &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "app", "online")}, connectSeq: []api.ConnectionDescriptor{native("um_1")}}
	info, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "app"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if info.Terminal == nil || info.Terminal.WSSEndpoint != "" || info.FileTransfer == nil || info.FileTransfer.Endpoint != "https://um_1/v1/file-transfers" {
		t.Fatalf("native target = %+v", info)
	}
	fc = &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "app", "online")}, connectSeq: []api.ConnectionDescriptor{native("um_2")}}
	if _, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "app"}); err == nil || !strings.Contains(err.Error(), "destination machine") {
		t.Fatalf("upload endpoint naming another machine: %v", err)
	}
}

func TestResolveRejectsTerminalHTTPPortMismatch(t *testing.T) {
	term := readyTerminal()
	term.Endpoints = api.TerminalEndpoints{QUIC: "quic://edge.paperboat.test:8443", WSS: "wss://edge.paperboat.test/v1/runtime"}
	response := readyUserMachineResponse(term)
	response.FileTransfer.Endpoint = "https://edge.paperboat.test:8443/v1/file-transfers"
	fc := &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "app", "online")}, connectSeq: []api.ConnectionDescriptor{response}}
	_, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "app"})
	if err == nil || !strings.Contains(err.Error(), "hosts do not match") {
		t.Fatalf("err = %v, want origin mismatch", err)
	}
}

func TestResolveRejectsFileTransferPortMismatch(t *testing.T) {
	response := readyUserMachineResponse(readyTerminal())
	response.FileTransfer.Endpoint = "https://edge.paperboat.test:8443/v1/file-transfers"
	fc := &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "app", "online")}, connectSeq: []api.ConnectionDescriptor{response}}
	_, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "app"})
	if err == nil || !strings.Contains(err.Error(), "validated terminal route") {
		t.Fatalf("err = %v, want file transfer origin mismatch", err)
	}
}

func TestResolveRequiresProfileConnectionPolicy(t *testing.T) {
	cfg := &config.Config{ServerURL: "https://api.paperboat.test"}
	_, err := NewAPIResolver(&fakeClient{}, cfg).Resolve(context.Background(), ConnectRequest{Machine: "app"})
	if err == nil || !strings.Contains(err.Error(), "ready_timeout_seconds") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveCapsRetryHintAtReadyDeadline(t *testing.T) {
	fc := &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "app", "online")}, connectSeq: []api.ConnectionDescriptor{{Environment: api.Environment{ResourceID: "um_1"}, Connectable: false, RetryAfterSeconds: 300, Status: "starting"}}}
	r := newTestResolver(fc)
	r.readyTimeout = 30 * time.Second
	var waited time.Duration
	r.sleep = func(_ context.Context, d time.Duration) error { waited = d; return context.Canceled }
	_, err := r.Resolve(context.Background(), ConnectRequest{Machine: "app"})
	if err == nil || waited <= 0 || waited > 30*time.Second {
		t.Fatalf("err=%v waited=%s", err, waited)
	}
}

func TestResolveSkipsTargetLookupForResolvedMachine(t *testing.T) {
	term := readyTerminal()
	term.Endpoints = api.TerminalEndpoints{QUIC: "quic://edge.paperboat.test:443", WSS: "wss://edge.paperboat.test/v1/runtime"}
	// The listing clients must never be consulted when the caller already
	// resolved the machine: any listing result would contradict the request.
	fc := &fakeClient{
		machinesErr: errors.New("listing must not be called"),
		machines:    []api.UserMachine{{ID: "um_other", Alias: "other"}},
		connectSeq:  []api.ConnectionDescriptor{readyUserMachineResponse(term)},
	}
	info, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{
		Machine:           "machine-ready",
		TerminalSessionID: "umts_1",
		ResolvedMachine:   &ResolvedMachine{ID: "um_1", Name: "machine-ready", State: "online", Generation: 3},
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if info.TargetKind != targetUserMachine || info.MachineID != "um_1" || info.Machine != "machine-ready" || info.MachineGeneration != 3 {
		t.Fatalf("info = %+v", info)
	}
	if fc.connectN != 1 || len(fc.connectSessionIDs) != 1 || fc.connectSessionIDs[0] != "umts_1" {
		t.Fatalf("connect calls = %d session ids = %v", fc.connectN, fc.connectSessionIDs)
	}
}

func TestResolveRejectsIncompleteResolvedMachine(t *testing.T) {
	fc := &fakeClient{machinesErr: errors.New("listing must not be called")}
	_, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "machine-ready", ResolvedMachine: &ResolvedMachine{ID: "um_1"}})
	if err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("err = %v", err)
	}
	_, err = newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "machine-ready", ResolvedMachine: &ResolvedMachine{Generation: 3}})
	if err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveRejectsResolvedMachineDescriptorForDifferentMachine(t *testing.T) {
	term := readyTerminal()
	term.Endpoints = api.TerminalEndpoints{QUIC: "quic://edge.paperboat.test:443", WSS: "wss://edge.paperboat.test/v1/runtime"}
	response := readyUserMachineResponse(term)
	response.Environment.ResourceID = "um_other"
	fc := &fakeClient{
		machinesErr: errors.New("listing must not be called"),
		connectSeq:  []api.ConnectionDescriptor{response},
	}
	_, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "machine-ready", ResolvedMachine: &ResolvedMachine{ID: "um_1", Name: "machine-ready", State: "online", Generation: 3}})
	if err == nil || !strings.Contains(err.Error(), "wrong machine") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveCreatesSessionAndDescriptorInOneRoundTrip(t *testing.T) {
	term := readyTerminal()
	term.Endpoints = api.TerminalEndpoints{QUIC: "quic://edge.paperboat.test:443", WSS: "wss://edge.paperboat.test/v1/runtime"}
	term.SessionID = "umts_1"
	fc := &fakeClient{
		machinesErr: errors.New("listing must not be called"),
		connectSeq:  []api.ConnectionDescriptor{readyUserMachineResponse(term)},
	}
	info, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{
		Machine:               "machine-ready",
		ResolvedMachine:       &ResolvedMachine{ID: "um_1", Name: "machine-ready", State: "online", Generation: 3},
		CreateTerminalSession: &TerminalSessionCreate{Name: "bench-1", IdempotencyKey: "pb-key-1", CWD: "/my project/日本"},
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if fc.createCWD != "/my project/日本" {
		t.Fatalf("cwd=%q", fc.createCWD)
	}
	if info.TerminalSession == nil || info.TerminalSession.ID != "umts_1" || info.TerminalSession.Name != "bench-1" {
		t.Fatalf("terminal session = %+v", info.TerminalSession)
	}
	if info.Terminal == nil || info.Terminal.SessionID != "umts_1" {
		t.Fatalf("terminal = %+v", info.Terminal)
	}
	if len(fc.connectSessionIDs) != 1 || fc.connectSessionIDs[0] != "pb-key-1" {
		t.Fatalf("create calls = %v", fc.connectSessionIDs)
	}
	if fc.statusN != 0 {
		t.Fatalf("connectable create-and-connect polled status %d times", fc.statusN)
	}
}

func TestResolveRejectsSessionCreationWithoutIdempotencyKey(t *testing.T) {
	fc := &fakeClient{machinesErr: errors.New("listing must not be called")}
	_, err := newTestResolver(fc).Resolve(context.Background(), ConnectRequest{Machine: "machine-ready", ResolvedMachine: &ResolvedMachine{ID: "um_1", Name: "hn", State: "online", Generation: 3}, CreateTerminalSession: &TerminalSessionCreate{Name: "named"}})
	if err == nil || !strings.Contains(err.Error(), "idempotency") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadinessDeadlineKeepsCauseWithoutResponseText(t *testing.T) {
	fc := &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "app", "online")}, connectSeq: []api.ConnectionDescriptor{{Status: "private_status", Reason: "private_credential"}}}
	r := newTestResolver(fc)
	r.sleep = func(context.Context, time.Duration) error { return context.DeadlineExceeded }
	_, err := r.Resolve(context.Background(), ConnectRequest{Machine: "app"})
	if !errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "private") {
		t.Fatalf("readiness deadline unsafe/lost cause: %v", err)
	}
}

func TestLocalTerminalRejectionsHaveExpectedDiagnosticStatus(t *testing.T) {
	for _, machine := range []api.UserMachine{{Capabilities: api.MachineCapabilities{}}, terminalHost("um_1", "app", "offline")} {
		err := terminalCapabilityError(machine)
		var apiErr *api.APIError
		if !errors.As(err, &apiErr) || apiErr.DiagnosticStatus() != 409 {
			t.Fatalf("capability rejection classified unexpected: %v", err)
		}
	}
	var apiErr *api.APIError
	if !errors.As(terminalConnectionError(api.ConnectionDescriptor{Status: "machine_revoked"}), &apiErr) || apiErr.DiagnosticStatus() != 403 {
		t.Fatal("revocation classified unexpected")
	}
}

func TestResolveStartingMachineChecksReadinessPromptly(t *testing.T) {
	fc := &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "app", "online")},
		connectSeq: []api.ConnectionDescriptor{{Environment: api.Environment{ResourceID: "um_1"}, Status: "starting", RetryAfterSeconds: 2}},
		statusSeq:  []api.ConnectionDescriptor{{Environment: api.Environment{ResourceID: "um_1"}, Status: "starting", RetryAfterSeconds: 2}}}
	r := newTestResolver(fc)
	var waits []time.Duration
	r.sleep = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		if len(waits) == 3 {
			return context.Canceled
		}
		return nil
	}
	_, _ = r.Resolve(t.Context(), ConnectRequest{Machine: "app"})
	for i, want := range []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond} {
		if len(waits) <= i || waits[i] != want {
			t.Fatalf("waits=%v, want 100/200/400 ms start", waits)
		}
	}
}

// A self-hosted terminal route carries the edge-only /v1/runtime/<host> prefix; the file-transfer endpoint on the
// same edge must not (the receiver serves /v1/file-transfers only).
func TestValidateFileTransferSelfHostedEndpointHasNoEdgePrefix(t *testing.T) {
	expires := time.Now().Add(time.Hour)
	transfer := readyFileTransfer(expires)
	transfer.Endpoint = "https://edge.example.test/v1/file-transfers"
	terminalURL, _ := secureEndpoint("wss://edge.example.test/v1/runtime/machine.example.test", "wss")
	r := newTestResolver(&fakeClient{})
	if err := r.validateFileTransfer(transfer, terminalURL, expires); err != nil {
		t.Fatal(err)
	}
	transfer.Endpoint = "https://edge.example.test/v1/runtime/machine.example.test/v1/file-transfers"
	if err := r.validateFileTransfer(transfer, terminalURL, expires); err == nil {
		t.Fatal("accepted the edge-prefixed endpoint")
	}
}

// A target the server lists online but that never applies the queued terminal operation (it is cut off from the API)
// ended in a 180 s wait and a generic "could not finish"; it is named, within a bound.
func TestResolveNamesATargetThatNeverConfirmsTheQueuedOperation(t *testing.T) {
	pending := api.ConnectionDescriptor{Environment: api.Environment{ResourceID: "um_1"}, Status: "helper_starting", Reason: terminalOperationPending}
	fc := &fakeClient{machines: []api.UserMachine{terminalHost("um_1", "studio-mac", "online")}, connectSeq: []api.ConnectionDescriptor{pending}, statusSeq: []api.ConnectionDescriptor{pending}}
	old := pendingOperationBound
	pendingOperationBound = 30 * time.Millisecond
	defer func() { pendingOperationBound = old }()
	r := newTestResolver(fc)
	r.sleep = func(context.Context, time.Duration) error { time.Sleep(10 * time.Millisecond); return nil }
	started := time.Now()
	_, err := r.Resolve(context.Background(), ConnectRequest{Machine: "um_1"})
	var refusal *api.APIError
	if !errors.As(err, &refusal) || refusal.Code != MachineUnreachableCode || !strings.Contains(refusal.Message, "studio-mac is not reachable from Paperboat") || !strings.Contains(refusal.Message, "may be offline") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(started) > 5*time.Second {
		t.Fatalf("took %s", time.Since(started))
	}
}
