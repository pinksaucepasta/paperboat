package tunnellease

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	tunnelshared "github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

type tunnelLeaseFake struct {
	madePermanent bool // between a renewal's or a stop's read and its write
	owners        map[string]bool
	offline       map[string]bool // owner is known but not online: create refuses, renew of an existing lease accepts
	publicDenied  string          // the team whose rule denies public tunnels
	stands        bool            // a team's tunnel whose maker only misses the SSO sign-in
	shared        map[string]bool
	issuers       map[string]string
	leases        map[string]tunnelstore.TunnelLeaseRecord
	operations    map[string]dbsqlc.Operation
	createKeys    map[string]string
	createHashes  map[string]string
	reconcile     tunnelstore.ReconcileTunnelLeasesV1Result
	reconciled    []tunnelstore.ReconcileTunnelLeasesV1Input
	createInput   []tunnelstore.CreateTunnelLeaseV1Input
	createErrors  []error
}

// Views describes the fake's leases by id, as the tunnel repository does.
func (f *tunnelLeaseFake) Views(_ context.Context, ids []string) (map[string]tunnelv1.TunnelView, error) {
	out := map[string]tunnelv1.TunnelView{}
	for _, lease := range f.leases {
		if !slices.Contains(ids, lease.ID) {
			continue
		}
		view := tunnelv1.TunnelView{ID: lease.ID, AccountID: lease.AccountID, CreatedByActorID: lease.ActorID, AccessMode: lease.AccessMode, StableEndpoint: lease.Endpoint,
			Generation: lease.Generation, ETag: fmt.Sprintf(`"%s:%d"`, lease.ID, lease.Generation), Target: &tunnelshared.Target{Scheme: lease.TargetScheme, Address: lease.TargetAddress, HostHeader: lease.HostHeader.String},
			Lease: &tunnelshared.Lease{OwnerSessionKind: lease.OwnerSessionKind, Deadline: lease.LeaseDeadline, State: lease.TerminalState}}
		if lease.UserDeadline.Valid {
			view.ExpiresAt = &lease.UserDeadline.Time
		}
		out[lease.ID] = view
	}
	return out, nil
}

func newTunnelLeaseFake() *tunnelLeaseFake {
	return &tunnelLeaseFake{
		owners: make(map[string]bool), offline: make(map[string]bool), shared: make(map[string]bool), issuers: make(map[string]string), leases: make(map[string]tunnelstore.TunnelLeaseRecord),
		operations: make(map[string]dbsqlc.Operation), createKeys: make(map[string]string), createHashes: make(map[string]string),
	}
}

func (f *tunnelLeaseFake) VerifyTunnelLeaseOwnerV1(ctx context.Context, accountID, ownerMachineID, accessMode string) (bool, error) {
	if f.offline[accountID+":"+ownerMachineID] {
		return false, tunnelstore.ErrOwnerOffline
	}
	return f.VerifyTunnelLeaseRenewOwnerV1(ctx, accountID, ownerMachineID, accessMode)
}

func (f *tunnelLeaseFake) VerifyTunnelLeaseRenewOwnerV1(ctx context.Context, accountID, ownerMachineID, accessMode string) (bool, error) {
	if ws, _ := workspace.FromContext(ctx); f.publicDenied != "" && ws.TeamID == f.publicDenied && accessMode == "public" {
		return false, tunnelstore.ErrLeasePublicationDenied
	}
	if len(f.owners) > 0 && !f.owners[accountID+":"+ownerMachineID] {
		return false, tunnelstore.ErrOwnerNotFound
	}
	shared := f.shared[accountID+":"+ownerMachineID]
	if shared && accessMode == "public" {
		return false, tunnelstore.ErrLeasePublicationDenied
	}
	return shared, nil
}

func (f *tunnelLeaseFake) GetTunnelLeaseV1(_ context.Context, accountID, tunnelID string) (tunnelstore.TunnelLeaseRecord, error) {
	lease, ok := f.leases[accountID+":"+tunnelID]
	if !ok {
		return tunnelstore.TunnelLeaseRecord{}, tunnelstore.ErrNotFound
	}
	return lease, nil
}

func (f *tunnelLeaseFake) CreateTunnelLeaseV1(_ context.Context, input tunnelstore.CreateTunnelLeaseV1Input) (tunnelstore.CreateTunnelLeaseV1Result, error) {
	f.createInput = append(f.createInput, input)
	if len(f.createErrors) > 0 {
		err := f.createErrors[0]
		f.createErrors = f.createErrors[1:]
		return tunnelstore.CreateTunnelLeaseV1Result{}, err
	}
	if existingID := f.createKeys[input.AccountID+":"+input.IdempotencyKey]; existingID != "" {
		if f.createHashes[input.AccountID+":"+input.IdempotencyKey] != string(input.RequestHash) {
			return tunnelstore.CreateTunnelLeaseV1Result{}, tunnelstore.ErrIdempotencyConflict
		}
		return tunnelstore.CreateTunnelLeaseV1Result{
			Lease: f.leases[input.AccountID+":"+existingID], Operation: f.operations[input.AccountID+":"+input.IdempotencyKey], Replayed: true,
		}, nil
	}
	lease := tunnelstore.TunnelLeaseRecord{LeasedTunnel: dbsqlc.LeasedTunnel{
		ID: input.LeaseID, Endpoint: input.Endpoint, AccountID: input.AccountID,
		ActorID: input.ActorID, OwnerMachineID: input.OwnerMachineID, OwnerSessionID: input.OwnerSessionID, OwnerSessionKind: input.OwnerSessionKind,
		TargetScheme: input.TargetScheme, TargetAddress: input.TargetAddress, HostHeader: input.HostHeader, AccessMode: input.AccessMode,
		LeaseDeadline: input.LeaseDeadline, UserDeadline: input.UserDeadline, SummaryCode: "pending", TerminalState: "active", CreatedAt: input.Now,
		LastRenewedAt: input.Now, Generation: 1,
	}}
	op := dbsqlc.Operation{ID: input.OperationID, AccountID: input.AccountID, IdempotencyKey: input.IdempotencyKey,
		RequestHash: input.RequestHash, OperationType: "tunnel.create", ResourceKind: "tunnel",
		ResourceID: sql.NullString{String: input.LeaseID, Valid: true}, Phase: "connecting", State: "running", Progress: 60,
		Outcome: "changed", CorrelationID: input.CorrelationID, CreatedAt: input.Now, UpdatedAt: input.Now}
	f.leases[input.AccountID+":"+lease.ID] = lease
	f.operations[input.AccountID+":"+input.IdempotencyKey] = op
	f.createKeys[input.AccountID+":"+input.IdempotencyKey] = lease.ID
	f.createHashes[input.AccountID+":"+input.IdempotencyKey] = string(input.RequestHash)
	return tunnelstore.CreateTunnelLeaseV1Result{Lease: lease, Operation: op}, nil
}

func (f *tunnelLeaseFake) RenewTunnelLeaseV1(_ context.Context, input tunnelstore.RenewTunnelLeaseV1Input) (tunnelstore.RenewTunnelLeaseV1Result, error) {
	key := input.AccountID + ":" + input.TunnelID
	lease, ok := f.leases[key]
	ok = ok && !f.madePermanent // the lease row is gone by the time of the write
	if !ok {
		return tunnelstore.RenewTunnelLeaseV1Result{}, tunnelstore.ErrNotFound
	}
	if lease.TerminalState != "active" {
		return tunnelstore.RenewTunnelLeaseV1Result{}, tunnelstore.ErrTunnelLeaseTerminal
	}
	lease.LeaseDeadline, lease.LastRenewedAt = input.LeaseDeadline, input.Now
	f.leases[key] = lease
	return tunnelstore.RenewTunnelLeaseV1Result{Lease: lease}, nil
}

func (f *tunnelLeaseFake) StopTunnelLeaseV1(_ context.Context, input tunnelstore.StopTunnelLeaseV1Input) (tunnelstore.StopTunnelLeaseV1Result, error) {
	key := input.AccountID + ":" + input.TunnelID
	lease, ok := f.leases[key]
	ok = ok && !f.madePermanent // the lease row is gone by the time of the write
	if !ok {
		return tunnelstore.StopTunnelLeaseV1Result{}, tunnelstore.ErrNotFound
	}
	if lease.TerminalState != "active" {
		return tunnelstore.StopTunnelLeaseV1Result{Lease: lease, Replayed: true}, nil
	}
	if lease.Generation != input.ExpectedGeneration {
		return tunnelstore.StopTunnelLeaseV1Result{}, tunnelstore.ErrGenerationConflict
	}
	lease.TerminalState = "stopped"
	lease.StoppedAt = sql.NullTime{Time: input.Now, Valid: true}
	lease.Generation++
	f.leases[key] = lease
	return tunnelstore.StopTunnelLeaseV1Result{Lease: lease}, nil
}

func (f *tunnelLeaseFake) ReconcileTunnelLeasesV1(_ context.Context, input tunnelstore.ReconcileTunnelLeasesV1Input) (tunnelstore.ReconcileTunnelLeasesV1Result, error) {
	f.reconciled = append(f.reconciled, input)
	return f.reconcile, nil
}

type incrementingReader struct{ next byte }

func (r *incrementingReader) Read(dst []byte) (int, error) {
	for index := range dst {
		dst[index] = r.next
		r.next++
	}
	return len(dst), nil
}

func testTunnelLeaseService(t *testing.T, fake *tunnelLeaseFake, now time.Time) *Service {
	t.Helper()
	counter := 0
	service, err := NewService(fake, Config{
		EndpointDomain: "tunnel.example.test", Tunnels: fake,
		LeaseDuration: 30 * time.Minute, MaxLease: 2 * time.Hour, OwnerGrace: 20 * time.Second,
		Now: func() time.Time { return now }, Random: &incrementingReader{},
		NewID: func(prefix string) (string, error) { counter++; return fmt.Sprintf("%s_%03d", prefix, counter), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func browserRequest() tunnelapi.RequestContext {
	return tunnelapi.RequestContext{Actor: tunnelapi.Actor{AccountID: "acct_1", ActorID: "user_1", Role: "user"}, RequestID: "req_1", CorrelationID: "cor_1"}
}

func machineRequest(machine string) tunnelapi.RequestContext {
	request := browserRequest()
	request.Actor.MachineID, request.Actor.HostID = machine, machine // both from the verified signature
	return request
}

func createInput(owner string) CreateRequest {
	return CreateRequest{OwnerMachineID: owner, OwnerSessionID: "session_1", OwnerSessionKind: "foreground", Target: Target{Scheme: "http", Address: "127.0.0.1:3000"}, IdempotencyKey: "create_1"}
}

func TestCreateDefaultsPublicAndAllocatesRandomEndpoint(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	result, err := service.Create(context.Background(), browserRequest(), createInput("machine_1"))
	if err != nil {
		t.Fatal(err)
	}
	if result.Tunnel.AccessMode != "public" {
		t.Fatalf("default tunnel policy = %#v", result.Tunnel)
	}
	if !regexp.MustCompile(`^https://[a-z]+-[a-z]+-[a-z]+-[0-9]{4}[.]tunnel[.]example[.]test$`).MatchString(result.Tunnel.StableEndpoint) {
		t.Fatalf("endpoint = %q", result.Tunnel.StableEndpoint)
	}
	if result.Operation.State != "running" {
		t.Fatalf("initial lifecycle = %#v operation=%#v", result.Tunnel, result.Operation)
	}
	if result.ETag == "" || strings.Contains(result.ETag, "machine") {
		t.Fatalf("etag leaked unexpected data: %q", result.ETag)
	}
	if len(fake.createInput) != 1 || fake.createInput[0].Endpoint != result.Tunnel.StableEndpoint {
		t.Fatalf("create input missing endpoint: %#v", fake.createInput)
	}
}

// pb tunnel <port> --host-header: the Host the origin receives is stored with the lease (lower case), shown on its
// projection, and refused for targets with no HTTP request to rewrite or for anything but a bare host name.
func TestCreateStoresTheHostHeaderOfAnHTTPTarget(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	input := createInput("machine_1")
	input.Target.HostHeader = " My-App.Example.test "
	result, err := service.Create(context.Background(), browserRequest(), input)
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Tunnel.Target.HostHeader; got != "my-app.example.test" {
		t.Fatalf("projected host header = %q", got)
	}
	if h := fake.createInput[0].HostHeader; !h.Valid || h.String != "my-app.example.test" {
		t.Fatalf("stored host header = %#v", h)
	}
	for name, target := range map[string]Target{
		"with a port": {Scheme: "http", Address: "127.0.0.1:3000", HostHeader: "app.example.test:8080"},
		"unix target": {Scheme: "unix", Address: "/tmp/app.sock", HostHeader: "app.example.test"},
		"a URL":       {Scheme: "http", Address: "127.0.0.1:3000", HostHeader: "https://app.example.test"},
		"white space": {Scheme: "http", Address: "127.0.0.1:3000", HostHeader: "app example.test"},
		"too long":    {Scheme: "http", Address: "127.0.0.1:3000", HostHeader: strings.Repeat("a", 254)},
	} {
		bad := createInput("machine_1")
		bad.IdempotencyKey = "create_bad_" + strings.ReplaceAll(name, " ", "_")
		bad.Target = target
		if _, err := service.Create(context.Background(), browserRequest(), bad); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v, want ErrInvalidInput", name, err)
		}
	}
}

func TestCreatePersistsNormalizedLeaseDomainsInLeaseTransaction(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	input := createInput("machine_1")
	input.Domains = []string{"*.Apps.Example.COM", "demo.example.com"}
	if _, err := service.Create(context.Background(), browserRequest(), input); err != nil {
		t.Fatal(err)
	}
	if len(fake.createInput) != 1 || len(fake.createInput[0].Domains) != 2 {
		t.Fatalf("domain create input = %+v", fake.createInput)
	}
	if got := fake.createInput[0].Domains; !slices.Equal(got, []string{"*.apps.example.com", "demo.example.com"}) {
		t.Fatalf("normalized domains = %v", got)
	}
	duplicate := createInput("machine_1")
	duplicate.IdempotencyKey = "create_duplicate"
	duplicate.Domains = []string{"DEMO.example.com", "demo.example.com"}
	if _, err := service.Create(context.Background(), browserRequest(), duplicate); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("duplicate domain error = %v", err)
	}
	if len(fake.createInput) != 1 {
		t.Fatalf("duplicate domains reached persistence: %d", len(fake.createInput))
	}
}

func TestCreateBindsSignedMachineAndAllowsBrowserMachineSelection(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_a"] = true
	fake.owners["acct_1:machine_b"] = true
	service := testTunnelLeaseService(t, fake, now)
	if _, err := service.Create(context.Background(), machineRequest("machine_a"), createInput("machine_b")); !errors.Is(err, ErrOwnerDenied) {
		t.Fatalf("machine reassignment error = %v", err)
	}
	if _, err := service.Create(context.Background(), machineRequest("machine_a"), createInput("machine_a")); err != nil {
		t.Fatalf("matching machine create: %v", err)
	}
	if _, err := service.Create(context.Background(), browserRequest(), CreateRequest{OwnerMachineID: "machine_b", OwnerSessionID: "session_2", OwnerSessionKind: "foreground", Target: Target{Scheme: "https", Address: "localhost:8443"}, IdempotencyKey: "create_2", AccessMode: "private"}); err != nil {
		t.Fatalf("browser machine selection: %v", err)
	}
	if fake.createInput[1].AccessMode != "private" || fake.createInput[1].TargetScheme != "https" {
		t.Fatalf("private create input = %#v", fake.createInput[1])
	}
}

// A machine that has just paired signs its request before its first report marks it online: its tunnel opens. Somebody else's
// request for an offline machine is told so, and a machine without the right is still refused.
func TestCreateOnAMachineNotYetOnline(t *testing.T) {
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_a"], fake.offline["acct_1:machine_a"] = true, true
	service := testTunnelLeaseService(t, fake, time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC))
	if _, err := service.Create(context.Background(), browserRequest(), createInput("machine_a")); !errors.Is(err, tunnelstore.ErrOwnerOffline) {
		t.Fatalf("a browser's create on an offline machine = %v, want ErrOwnerOffline", err)
	}
	if _, err := service.Create(context.Background(), machineRequest("machine_b"), createInput("machine_b")); !errors.Is(err, tunnelstore.ErrOwnerNotFound) || errors.Is(err, tunnelstore.ErrOwnerOffline) {
		t.Fatalf("a create without the right = %v, want ErrOwnerNotFound", err)
	}
	if _, err := service.Create(context.Background(), machineRequest("machine_a"), createInput("machine_a")); err != nil {
		t.Fatalf("the machine's own create before it is online: %v", err)
	}
	if len(fake.createInput) != 1 || !fake.createInput[0].SignedByOwner {
		t.Fatalf("stored %+v, want one create signed by its machine", fake.createInput)
	}
}

func TestCreateRejectsLiveCLIClientSessionAsLeaseOwnerMachine(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	// The fake models the production owner query: only an eligible online
	// user_machines ID is present. A live CLI session ID is deliberately not a
	// tunnel owner, even when it belongs to the same account.
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	if _, err := service.Create(context.Background(), browserRequest(), createInput("cli_session_1")); !errors.Is(err, tunnelstore.ErrOwnerNotFound) {
		t.Fatalf("live CLI session owner error = %v, want owner not found", err)
	}
	if len(fake.createInput) != 0 {
		t.Fatalf("rejected CLI session was persisted: %d create calls", len(fake.createInput))
	}
}

func TestBrowserCannotRenewAnOwnerSessionLease(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	created, err := service.Create(context.Background(), browserRequest(), createInput("machine_1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Renew(context.Background(), browserRequest(), created.Tunnel.ID, "session_1"); !errors.Is(err, ErrOwnerDenied) {
		t.Fatalf("browser renewal error = %v, want ownership denial", err)
	}
	if got := fake.leases["acct_1:"+created.Tunnel.ID].Generation; got != 1 {
		t.Fatalf("browser renewal changed lease generation to %d", got)
	}
	if stopped, err := service.Stop(context.Background(), browserRequest(), created.Tunnel.ID, MutationRequest{ExpectedGeneration: 1, IdempotencyKey: "stop_browser"}); err != nil || stopped.Tunnel.Lease.State != "stopped" {
		t.Fatalf("same-account browser stop = %#v, %v", stopped, err)
	}
}

func TestCreateDeadlineIsMaximumAndRenewStopUseGeneration(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	input := createInput("machine_1")
	deadline := now.Add(45 * time.Minute)
	input.ExpiresAt = &deadline
	created, err := service.Create(context.Background(), browserRequest(), input)
	if err != nil {
		t.Fatal(err)
	}
	if created.Tunnel.ExpiresAt == nil || !created.Tunnel.ExpiresAt.Equal(deadline) || !created.Tunnel.Lease.Deadline.Equal(deadline) {
		t.Fatalf("deadline projection = %#v", created.Tunnel)
	}
	renewed, err := service.Renew(context.Background(), machineRequest("machine_1"), created.Tunnel.ID, "session_1")
	if err != nil {
		t.Fatal(err)
	}
	if renewed.Tunnel.Lease.Deadline.After(deadline) {
		t.Fatalf("renewal exceeded deadline: %#v", renewed.Tunnel)
	}
	stopped, err := service.Stop(context.Background(), machineRequest("machine_1"), created.Tunnel.ID, MutationRequest{ExpectedGeneration: 1, IdempotencyKey: "stop_1"})
	if err != nil {
		t.Fatal(err)
	}
	if stopped.Tunnel.Lease.State != "stopped" {
		t.Fatalf("stop projection = %#v", stopped.Tunnel)
	}
	replayed, err := service.Stop(context.Background(), machineRequest("machine_1"), created.Tunnel.ID, MutationRequest{ExpectedGeneration: 2, IdempotencyKey: "stop_2"})
	if err != nil || !replayed.Replayed {
		t.Fatalf("idempotent terminal stop = %#v, %v", replayed, err)
	}
}

func TestCreateIdempotencyReplaysSameLease(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	input := createInput("machine_1")
	first, err := service.Create(context.Background(), browserRequest(), input)
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.Create(context.Background(), browserRequest(), input)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Replayed || first.Tunnel.ID != second.Tunnel.ID || first.Operation.ID != second.Operation.ID || first.Tunnel.StableEndpoint != second.Tunnel.StableEndpoint || len(fake.createInput) != 2 {
		t.Fatalf("replay = %#v create calls=%d", second, len(fake.createInput))
	}
}

func TestCreateRetriesOnlyTypedEndpointConflict(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	fake.createErrors = []error{tunnelstore.ErrEndpointConflict}
	service := testTunnelLeaseService(t, fake, now)
	if _, err := service.Create(context.Background(), browserRequest(), createInput("machine_1")); err != nil {
		t.Fatalf("typed endpoint conflict should retry: %v", err)
	}
	if len(fake.createInput) != 2 || fake.createInput[0].Endpoint == fake.createInput[1].Endpoint {
		t.Fatalf("retry inputs = %#v", fake.createInput)
	}

	fake = newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	fake.createErrors = []error{fmt.Errorf("wrapped unrelated conflict: %w", tunnelstore.ErrConflict)}
	service = testTunnelLeaseService(t, fake, now)
	if _, err := service.Create(context.Background(), browserRequest(), createInput("machine_1")); !errors.Is(err, tunnelstore.ErrConflict) {
		t.Fatalf("unrelated conflict = %v", err)
	}
	if len(fake.createInput) != 1 {
		t.Fatalf("unrelated conflict retried, inputs = %d", len(fake.createInput))
	}
}

func TestCreateRejectsNonLoopbackAndNonCanonicalTargets(t *testing.T) {
	cases := []string{
		"localhost", "http://localhost:3000", "http://user@127.0.0.1:3000", "127.0.0.1:bad",
		"127.0.0.1:0", "127.0.0.1:65536", "192.168.1.10:3000", "127.0.0.1:3000/path", "127.0.0.1:3000?x=1",
	}
	for _, address := range cases {
		t.Run(address, func(t *testing.T) {
			if tunnelstore.ValidLeaseTargetV1("http", address, "public") {
				t.Fatalf("accepted invalid target %q", address)
			}
		})
	}
	for _, address := range []string{"127.0.0.1:3000", "[::1]:8443", "localhost:3000"} {
		if !tunnelstore.ValidLeaseTargetV1("http", address, "public") {
			t.Fatalf("rejected local target %q", address)
		}
	}
}

func TestCreateValidatesLeaseTargetSchemesAndPrivateTCP(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	valid := []struct {
		name, scheme, address, access, key string
	}{
		{"h2c", "h2c", "127.0.0.1:5000", "public", "create_h2c"},
		{"unix", "unix", "/run/paperboat.sock", "public", "create_unix"},
		{"private tcp", "tcp", "10.0.0.4:5432", "private", "create_tcp"},
	}
	for _, test := range valid {
		t.Run(test.name, func(t *testing.T) {
			input := createInput("machine_1")
			input.Target = Target{Scheme: test.scheme, Address: test.address}
			input.AccessMode, input.IdempotencyKey = test.access, test.key
			if _, err := service.Create(context.Background(), browserRequest(), input); err != nil {
				t.Fatalf("create %s: %v", test.name, err)
			}
		})
	}
	invalid := []struct {
		name, scheme, address, access string
	}{
		{"public tcp", "tcp", "10.0.0.4:5432", "public"},
		{"remote http", "http", "10.0.0.4:80", "public"},
		{"relative unix", "unix", "app.sock", "private"},
	}
	for _, test := range invalid {
		t.Run(test.name, func(t *testing.T) {
			input := createInput("machine_1")
			input.Target = Target{Scheme: test.scheme, Address: test.address}
			input.AccessMode, input.IdempotencyKey = test.access, "invalid_"+test.name
			if _, err := service.Create(context.Background(), browserRequest(), input); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("create %s error = %v", test.name, err)
			}
		})
	}
}

func TestReconcilePassesTheGracesAndReturnsTheEndedLeases(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	service := testTunnelLeaseService(t, fake, now)
	fake.reconcile = tunnelstore.ReconcileTunnelLeasesV1Result{
		Expired:   []tunnelstore.TunnelLeaseRecord{{LeasedTunnel: dbsqlc.LeasedTunnel{ID: "tun_exp", TerminalState: "expired"}}},
		OwnerLost: []tunnelstore.TunnelLeaseRecord{{LeasedTunnel: dbsqlc.LeasedTunnel{ID: "tun_lost", TerminalState: "owner_lost"}}},
	}
	got, err := service.Reconcile(context.Background(), "worker_1", "cor_reconcile", "req_reconcile")
	if err != nil || len(got.Expired) != 1 || got.Expired[0].ID != "tun_exp" || len(got.OwnerLost) != 1 || got.OwnerLost[0].ID != "tun_lost" {
		t.Fatalf("reconciliation = %#v, %v", got, err)
	}
	if in := fake.reconciled[0]; in.ActorType != "system" || !in.Now.Equal(now) || in.OwnerGrace != 20*time.Second || in.BackgroundOwnerGrace != DefaultBackgroundOwnerGrace || in.Limit != ReconcileBatchSize {
		t.Fatalf("reconcile input = %#v", in)
	}
	if _, err := service.Reconcile(context.Background(), " ", "cor", "req"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("reconcile without an actor: %v", err)
	}
}

func TestNewServiceRejectsInvalidEndpointDomainAndMissingViews(t *testing.T) {
	fake := newTunnelLeaseFake()
	if _, err := NewService(fake, Config{EndpointDomain: "https://bad.example", Tunnels: fake}); err == nil {
		t.Fatal("accepted endpoint URL instead of host")
	}
	if _, err := NewService(fake, Config{EndpointDomain: "tunnel.example"}); err == nil {
		t.Fatal("accepted a service that cannot describe its tunnels")
	}
}

var _ io.Reader = (*incrementingReader)(nil)

func (f *tunnelLeaseFake) ResolveLeaseManagementAccountV1(_ context.Context, actor, leased string) (string, error) {
	for _, lease := range f.leases {
		if lease.ID == leased && (lease.AccountID == actor || (f.shared[actor+":"+lease.OwnerMachineID] && lease.AccessMode != "public")) {
			return lease.AccountID, nil
		}
	}
	return "", tunnelstore.ErrNotFound
}

func (f *tunnelLeaseFake) ResolveTunnelLeaseMachineAccountV1(_ context.Context, issuer, machine, leased string) (string, error) {

	for _, lease := range f.leases {
		if lease.ID == leased && lease.OwnerMachineID == machine && (lease.AccountID == issuer || f.issuers[machine] == issuer) {
			return lease.AccountID, nil
		}
	}
	return "", tunnelstore.ErrOwnerNotFound
}

func (f *tunnelLeaseFake) TunnelLeaseStandsV1(context.Context, string, bool) (bool, bool, error) {
	return true, f.stands, nil
}

// A machine renews its tunnels in a request that names no workspace: a team's deny of public tunnels refuses the renewal of its
// own, foreground or not, as it refuses a new one, and says nothing about the others.
func TestRenewalAsksTheTunnelsOwnTeam(t *testing.T) {
	fake := newTunnelLeaseFake()
	fake.publicDenied = "team-one"
	service := testTunnelLeaseService(t, fake, time.Now().UTC().Truncate(time.Second))
	for _, kind := range []string{"foreground", "local_lease"} {
		for team, want := range map[string]error{"": nil, "team-one": tunnelstore.ErrLeasePublicationDenied, "team-two": nil} {
			lease := tunnelstore.TunnelLeaseRecord{LeasedTunnel: dbsqlc.LeasedTunnel{ID: "tunnel_1", AccountID: "acct_1", OwnerMachineID: "machine_1", OwnerSessionKind: kind,
				AccessMode: "public", OwnerTeamID: sql.NullString{String: team, Valid: team != ""}, UserDeadline: sql.NullTime{Time: time.Now().Add(time.Hour), Valid: kind == "local_lease"}}}
			if _, err := service.verifyRenewOwner(context.Background(), lease); !errors.Is(err, want) {
				t.Errorf("%s in %q: %v, want %v", kind, team, err, want)
			}
		}
	}
}

// A team's tunnel is renewed while its maker only misses the SSO sign-in; a lazy one never by that way.
func TestRenewalGoesOnWithoutTheMakersSSO(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	input := createInput("machine_1")
	input.AccessMode = "private"
	created, err := service.Create(context.Background(), browserRequest(), input)
	if err != nil {
		t.Fatal(err)
	}
	current := fake.leases[created.Tunnel.ID]
	fake.owners["acct_1:machine_1"] = false
	if _, err := service.verifyRenewOwner(context.Background(), current); !errors.Is(err, tunnelstore.ErrOwnerNotFound) {
		t.Fatalf("a refused maker's renewal: %v", err)
	}
	fake.stands = true
	if shared, err := service.verifyRenewOwner(context.Background(), current); err != nil || !shared {
		t.Fatalf("renewal without the sign-in: shared=%v, %v", shared, err)
	}
	current.OwnerSessionKind = "lazy_runtime"
	if _, err := service.verifyRenewOwner(context.Background(), current); err == nil {
		t.Fatal("a refused lazy tunnel was renewed")
	}
}

func TestSharedLeaseKeepsRequesterOwnershipAndBoundsRenewal(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	fake.shared["acct_1:machine_1"] = true
	fake.issuers["machine_1"] = "enroller"
	service := testTunnelLeaseService(t, fake, now)
	input := createInput("machine_1")
	if _, err := service.Create(context.Background(), browserRequest(), input); !errors.Is(err, tunnelstore.ErrLeasePublicationDenied) {
		t.Fatalf("default public shared publication: %v", err)
	}
	if len(fake.createInput) != 0 {
		t.Fatal("public denial occurred after persistence")
	}
	input.AccessMode = "private"
	created, err := service.Create(context.Background(), browserRequest(), input)
	if err != nil {
		t.Fatal(err)
	}
	if created.Tunnel.AccountID != "acct_1" || created.Tunnel.CreatedByActorID != "user_1" || created.Tunnel.Lease.Deadline.After(now.Add(5*time.Minute)) {
		t.Fatalf("shared owner/expiry changed: %+v", created.Tunnel)
	}
	proof := machineRequest("machine_1")
	proof.Actor.HostID = "machine_1"
	proof.Actor.AccountID = "enroller"
	proof.Actor.ActorID = "enroller"
	renewed, err := service.Renew(context.Background(), proof, created.Tunnel.ID, "session_1")
	if err != nil {
		t.Fatal(err)
	}
	if renewed.Tunnel.AccountID != "acct_1" || renewed.Tunnel.Lease.Deadline.After(now.Add(5*time.Minute)) {
		t.Fatal("renewal stole ownership or exceeded revocation bound")
	}
	fake.owners["acct_1:machine_1"] = false
	if _, err = service.Renew(context.Background(), proof, created.Tunnel.ID, "session_1"); !errors.Is(err, tunnelstore.ErrOwnerNotFound) {
		t.Fatalf("revoked member renewal: %v", err)
	}
	other := proof
	other.Actor.MachineID = "machine_other"
	if _, err = service.Renew(context.Background(), other, created.Tunnel.ID, "session_1"); !errors.Is(err, ErrOwnerDenied) {
		t.Fatalf("other machine accessed lease: %v", err)
	}
	if _, err = service.Stop(context.Background(), proof, created.Tunnel.ID, MutationRequest{ExpectedGeneration: 1, IdempotencyKey: "cleanup"}); err != nil {
		t.Fatalf("target cannot end a revoked lease for cleanup: %v", err)
	}
}

func TestSharedManagerStopsExistingLeaseWithoutRenewing(t *testing.T) {
	now := time.Now().UTC()
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	input := createInput("machine_1")
	input.AccessMode = "private"
	created, err := service.Create(context.Background(), browserRequest(), input)
	if err != nil {
		t.Fatal(err)
	}
	manager := browserRequest()
	manager.Actor.AccountID, manager.Actor.ActorID, manager.Actor.MachineID = "member", "member", "cli_session"
	fake.shared["member:machine_1"] = true
	mutation := MutationRequest{ExpectedGeneration: 1, IdempotencyKey: "manager_stop"}
	if _, err := service.Renew(context.Background(), manager, created.Tunnel.ID, "session_1"); !errors.Is(err, ErrOwnerDenied) {
		t.Fatalf("manager renewal: %v", err)
	}
	stopped, err := service.Stop(context.Background(), manager, created.Tunnel.ID, mutation)
	if err != nil || stopped.Tunnel.AccountID != "acct_1" {
		t.Fatalf("manager stop account=%q err=%v", stopped.Tunnel.AccountID, err)
	}
	fake.shared["member:machine_1"] = false
	if _, err := service.Stop(context.Background(), manager, created.Tunnel.ID, mutation); !errors.Is(err, tunnelstore.ErrNotFound) {
		t.Fatalf("withdrawn manager replay: %v", err)
	}
}

func TestCreateOwnerSessionKindBindsIdentity(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	input := createInput("machine_1")
	input.OwnerSessionKind = "local_lease"
	result, err := service.Create(context.Background(), browserRequest(), input)
	if err != nil {
		t.Fatal(err)
	}
	if result.Tunnel.Lease.OwnerSessionKind != "local_lease" || len(fake.createInput) != 1 || fake.createInput[0].OwnerSessionKind != "local_lease" {
		t.Fatal("local lease kind lost before it is stored")
	}
	initial := hashCreateRequest(input)
	input.OwnerSessionKind = "foreground"
	if hashCreateRequest(input) == initial {
		t.Fatal("owner lifecycle kind not bound to create hash")
	}
	if _, err := service.Create(context.Background(), browserRequest(), input); !errors.Is(err, tunnelstore.ErrIdempotencyConflict) {
		t.Fatalf("kind change replay: %v", err)
	}
	for _, kind := range []string{"", "unknown", "lazy_runtime"} {
		input.OwnerSessionKind = kind
		input.IdempotencyKey = "invalid-kind-" + kind
		if _, err := service.Create(context.Background(), browserRequest(), input); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("invalid explicit lifecycle kind %q: %v", kind, err)
		}
	}
}

type leaseCycleError struct{}

func (*leaseCycleError) Error() string { panic("private error text must not be evaluated") }

func (e *leaseCycleError) Unwrap() error { return e }

func TestLeaseEndpointMixedFailureDoesNotRetryAndRecovers(t *testing.T) {
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	mixed := errors.Join(tunnelstore.ErrEndpointConflict, syscall.EIO)
	fake.createErrors = []error{mixed}
	service := testTunnelLeaseService(t, fake, time.Now().UTC())
	input := createInput("machine_1")
	if _, err := service.Create(context.Background(), browserRequest(), input); err != mixed || len(fake.createInput) != 1 {
		t.Fatal("mixed endpoint failure retried or lost its cause")
	}
	if _, err := service.Create(context.Background(), browserRequest(), input); err != nil {
		t.Fatal(err)
	}
	if len(fake.createInput) != 2 {
		t.Fatal("corrected request did not recover")
	}
	if isEndpointConflict(&leaseCycleError{}) {
		t.Fatal("cyclic cause authorized retry")
	}
}

type leaseOwnerFailureRepository struct {
	*tunnelLeaseFake
	err error
}

func (r *leaseOwnerFailureRepository) ResolveTunnelLeaseMachineAccountV1(context.Context, string, string, string) (string, error) {
	return "", r.err
}

func (f *tunnelLeaseFake) TunnelTemporary(_ context.Context, id string) (bool, error) {
	_, ok := f.leases[id]
	return ok, nil
}

func TestLeaseOwnerDenialRetainsOriginalAndMixedFailure(t *testing.T) {
	fake := newTunnelLeaseFake()
	service := testTunnelLeaseService(t, fake, time.Now().UTC())
	original := fmt.Errorf("private lookup: %w", tunnelstore.ErrOwnerNotFound)
	repository := &leaseOwnerFailureRepository{tunnelLeaseFake: fake, err: original}
	service.repository = repository
	_, err := service.machineLeaseRequest(context.Background(), machineRequest("machine_1"), "tunnel_1")
	if !errors.Is(err, ErrOwnerDenied) || !errors.Is(err, original) || err.Error() != "tunnel lease ownership denied" {
		t.Fatal("owner denial lost original cause or exposed lookup text")
	}
	repository.err = errors.Join(original, syscall.EIO)
	_, err = service.machineLeaseRequest(context.Background(), machineRequest("machine_1"), "tunnel_1")
	if err != repository.err || errors.Is(err, ErrOwnerDenied) {
		t.Fatal("independent failure became a proven denial")
	}
	repository.err = &leaseCycleError{}
	_, err = service.machineLeaseRequest(context.Background(), machineRequest("machine_1"), "tunnel_1")
	if err != repository.err {
		t.Fatal("unresolved owner failure was replaced")
	}
}

// The first renew after a wake can reach the server before the machine's heartbeat marks it online again.
func TestForegroundRenewIsAcceptedWhileTheOwnerIsNotYetOnline(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	created, err := service.Create(context.Background(), browserRequest(), createInput("machine_1"))
	if err != nil {
		t.Fatal(err)
	}
	fake.offline["acct_1:machine_1"] = true
	renewed, err := service.Renew(context.Background(), machineRequest("machine_1"), created.Tunnel.ID, "session_1")
	if err != nil || !renewed.Tunnel.Lease.Deadline.After(created.Tunnel.Lease.Deadline.Add(-time.Second)) {
		t.Fatalf("foreground renew with an owner that is not online yet = %#v, %v", renewed.Tunnel, err)
	}
	delete(fake.owners, "acct_1:machine_1")
	fake.owners["acct_1:other"] = true
	if _, err = service.Renew(context.Background(), machineRequest("machine_1"), created.Tunnel.ID, "session_1"); !errors.Is(err, tunnelstore.ErrOwnerNotFound) {
		t.Fatalf("renew by a revoked owner = %v, want ErrOwnerNotFound", err)
	}
}

// A background temporary tunnel (user deadline) keeps today's strict owner check on renew.
func TestBackgroundRenewStillNeedsTheOwnerOnline(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	input := createInput("machine_1")
	input.OwnerSessionKind = "local_lease"
	deadline := now.Add(45 * time.Minute)
	input.ExpiresAt = &deadline
	created, err := service.Create(context.Background(), browserRequest(), input)
	if err != nil {
		t.Fatal(err)
	}
	fake.offline["acct_1:machine_1"] = true
	if _, err = service.Renew(context.Background(), machineRequest("machine_1"), created.Tunnel.ID, "session_1"); !errors.Is(err, tunnelstore.ErrOwnerNotFound) {
		t.Fatalf("background renew with an offline owner = %v, want ErrOwnerNotFound", err)
	}
}

type defaultAccessFake struct {
	*tunnelLeaseFake
	mode string
	err  error
}

func (f defaultAccessFake) DefaultLeaseAccessV1(context.Context, string) (string, error) {
	return f.mode, f.err
}

// A temporary tunnel created without an access mode takes the workspace policy's default; a choice wins, TCP is always private,
// and an unreadable policy refuses the create instead of publishing.
func TestCreateTakesTheWorkspaceDefaultAccess(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, workspace, chosen, scheme, want string
		err                                   error
	}{
		{"default", "private", "", "http", "private", nil},
		{"team default", "team", "", "http", "team", nil},
		{"choice wins", "private", "public", "http", "public", nil},
		{"tcp", "public", "", "tcp", "private", nil},
		{"unreadable policy", "", "", "http", "", errors.New("policy unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newTunnelLeaseFake()
			fake.owners["acct_1:machine_1"] = true
			service := testTunnelLeaseService(t, fake, now)
			service.repository = defaultAccessFake{fake, tc.workspace, tc.err}
			input := createInput("machine_1")
			input.AccessMode, input.Target.Scheme = tc.chosen, tc.scheme
			result, err := service.Create(context.Background(), browserRequest(), input)
			if tc.err != nil {
				if !errors.Is(err, tc.err) || len(fake.createInput) != 0 {
					t.Fatalf("err = %v, created %d", err, len(fake.createInput))
				}
				return
			}
			if err != nil || result.Tunnel.AccessMode != tc.want {
				t.Fatalf("access = %q, err = %v, want %q", result.Tunnel.AccessMode, err, tc.want)
			}
		})
	}
}

// The production store reads the workspace policy; without this method a private default would silently be public.
var _ interface {
	DefaultLeaseAccessV1(context.Context, string) (string, error)
} = (*tunnelstore.Store)(nil)

// TunnelPermanent: whether a test made the fake's tunnels permanent.
func (f *tunnelLeaseFake) TunnelPermanent(context.Context, string, string) (bool, error) {
	return f.madePermanent, nil
}

// A tunnel made permanent between the read of its lease and the write is named as such, not as missing.
func TestRenewAndStopOfATunnelMadePermanentMeanwhile(t *testing.T) {
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC))
	created, err := service.Create(context.Background(), browserRequest(), createInput("machine_1"))
	if err != nil {
		t.Fatal(err)
	}
	fake.madePermanent = true
	if _, err := service.Renew(context.Background(), machineRequest("machine_1"), created.Tunnel.ID, "session_1"); !errors.Is(err, ErrPermanent) {
		t.Errorf("renew: %v", err)
	}
	if _, err := service.Stop(context.Background(), browserRequest(), created.Tunnel.ID, MutationRequest{ExpectedGeneration: 1, IdempotencyKey: "stop_1"}); !errors.Is(err, ErrPermanent) {
		t.Errorf("stop: %v", err)
	}
}
