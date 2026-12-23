package tunnellease

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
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
)

type tunnelLeaseFake struct {
	owners         map[string]bool
	offline        map[string]bool // owner is known but not online: create refuses, renew of an existing lease accepts
	shared         map[string]bool
	issuers        map[string]string
	leases         map[string]tunnelstore.TunnelLeaseRecord
	operations     map[string]dbsqlc.Operation
	createKeys     map[string]string
	createHashes   map[string]string
	readyCalls     int
	countCalls     int
	uncertainCalls int
	readyInputs    []tunnelstore.MarkTunnelLeaseReadyV1Input
	uncertainErr   error
	// uncertainCtxErr and uncertainBudget are the marker's context as it was called.
	uncertainCtxErr error
	uncertainBudget time.Duration
	reconcile       tunnelstore.ReconcileTunnelLeasesV1Result
	createInput     []tunnelstore.CreateTunnelLeaseV1Input
	createErrors    []error
}

func newTunnelLeaseFake() *tunnelLeaseFake {
	return &tunnelLeaseFake{
		owners: make(map[string]bool), offline: make(map[string]bool), shared: make(map[string]bool), issuers: make(map[string]string), leases: make(map[string]tunnelstore.TunnelLeaseRecord),
		operations: make(map[string]dbsqlc.Operation), createKeys: make(map[string]string), createHashes: make(map[string]string),
	}
}

func (f *tunnelLeaseFake) VerifyTunnelLeaseOwnerV1(ctx context.Context, accountID, ownerMachineID, accessMode string) (bool, error) {
	if f.offline[accountID+":"+ownerMachineID] {
		return false, tunnelstore.ErrOwnerNotFound
	}
	return f.VerifyTunnelLeaseRenewOwnerV1(ctx, accountID, ownerMachineID, accessMode)
}

func (f *tunnelLeaseFake) VerifyTunnelLeaseRenewOwnerV1(_ context.Context, accountID, ownerMachineID, accessMode string) (bool, error) {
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

func (f *tunnelLeaseFake) GetTunnelLeaseCreateOperationV1(_ context.Context, accountID, tunnelID string) (dbsqlc.Operation, error) {
	for _, operation := range f.operations {
		if operation.AccountID == accountID && operation.OperationType == "tunnel.create" && operation.ResourceID.Valid && operation.ResourceID.String == tunnelID {
			return operation, nil
		}
	}
	return dbsqlc.Operation{}, tunnelstore.ErrNotFound
}

func (f *tunnelLeaseFake) ListTunnelLeasesV1(_ context.Context, input tunnelstore.ListTunnelLeasesV1Input) ([]tunnelstore.TunnelLeaseRecord, error) {
	items := make([]tunnelstore.TunnelLeaseRecord, 0)
	for key, lease := range f.leases {
		if strings.HasPrefix(key, input.AccountID+":") {
			items = append(items, lease)
		}
	}
	return items, nil
}

func (f *tunnelLeaseFake) CountTunnelLeasesV1(ctx context.Context, account string) (int, error) {
	f.countCalls++
	items, err := f.ListTunnelLeasesV1(ctx, tunnelstore.ListTunnelLeasesV1Input{AccountID: account})
	return len(items), err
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
		LeaseDeadline: input.LeaseDeadline, UserDeadline: input.UserDeadline, AllocationState: "pending",
		EdgeState: "pending", OriginState: "unknown", TerminalState: "active", CreatedAt: input.Now,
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
	if !ok {
		return tunnelstore.StopTunnelLeaseV1Result{}, tunnelstore.ErrNotFound
	}
	if lease.TerminalState != "active" {
		return tunnelstore.StopTunnelLeaseV1Result{Lease: lease, Replayed: true}, nil
	}
	if lease.Generation != input.ExpectedGeneration {
		return tunnelstore.StopTunnelLeaseV1Result{}, tunnelstore.ErrGenerationConflict
	}
	lease.AllocationState, lease.EdgeState, lease.TerminalState = "released", "released", "stopped"
	lease.StoppedAt = sql.NullTime{Time: input.Now, Valid: true}
	lease.Generation++
	f.leases[key] = lease
	return tunnelstore.StopTunnelLeaseV1Result{Lease: lease}, nil
}

func (f *tunnelLeaseFake) MarkTunnelLeaseReadyV1(_ context.Context, input tunnelstore.MarkTunnelLeaseReadyV1Input) (tunnelstore.TunnelLeaseRecord, error) {
	f.readyCalls++
	f.readyInputs = append(f.readyInputs, input)
	key := input.AccountID + ":" + input.TunnelID
	lease, ok := f.leases[key]
	if !ok {
		return tunnelstore.TunnelLeaseRecord{}, tunnelstore.ErrNotFound
	}
	if lease.Generation != input.ExpectedGeneration {
		return tunnelstore.TunnelLeaseRecord{}, tunnelstore.ErrGenerationConflict
	}
	lease.AllocationState, lease.EdgeState, lease.OriginState = input.AllocationState, input.EdgeState, input.OriginState
	if input.AllocationState == "failed" {
		lease.TerminalState = "failed"
		lease.StoppedAt = sql.NullTime{Time: input.Now, Valid: true}
	}
	if input.AllocationState == "ready" && input.EdgeState == "ready" && input.OriginState == "ready" && !lease.ReadyAt.Valid {
		lease.ReadyAt = sql.NullTime{Time: input.Now, Valid: true}
	}
	lease.Generation++
	f.leases[key] = lease
	return lease, nil
}

func (f *tunnelLeaseFake) MarkTunnelLeaseDispatchUncertainV1(ctx context.Context, input tunnelstore.MarkTunnelLeaseDispatchUncertainV1Input) error {
	f.uncertainCalls++
	f.uncertainCtxErr = ctx.Err()
	if deadline, ok := ctx.Deadline(); ok {
		f.uncertainBudget = time.Until(deadline)
	}
	if f.uncertainErr != nil {
		return f.uncertainErr
	}
	for operationID, operation := range f.operations {
		if operation.AccountID == input.AccountID && operation.ResourceID.Valid && operation.ResourceID.String == input.TunnelID {
			operation.State, operation.ErrorCode, operation.Outcome = "uncertain", sql.NullString{String: input.ErrorCode, Valid: true}, "uncertain"
			operation.Retrying = true
			f.operations[operationID] = operation
			return nil
		}
	}
	return nil
}

func (f *tunnelLeaseFake) ReconcileTunnelLeasesV1(_ context.Context, _ tunnelstore.ReconcileTunnelLeasesV1Input) (tunnelstore.ReconcileTunnelLeasesV1Result, error) {
	return f.reconcile, nil
}

type incrementingReader struct{ next byte }

type leaseDomainsFake map[string][]tunnelv1.DomainView

func (f leaseDomainsFake) LeaseDomains(context.Context, []string) (map[string][]tunnelv1.DomainView, error) {
	return f, nil
}

type recordingDispatcher struct {
	calls     []DispatchRequest
	sessions  map[string]struct{}
	nextError error
	nextState string
}

func (d *recordingDispatcher) Dispatch(_ context.Context, request DispatchRequest) (DispatchOutcome, error) {
	d.calls = append(d.calls, request)
	if d.sessions == nil {
		d.sessions = make(map[string]struct{})
	}
	d.sessions[request.OperationID] = struct{}{}
	if d.nextError != nil {
		err := d.nextError
		d.nextError = nil
		return DispatchOutcome{}, err
	}
	if d.nextState != "" {
		state := d.nextState
		d.nextState = ""
		return DispatchOutcome{Schema: Schema, Kind: LeaseDispatchKind, TunnelID: request.TunnelID, OperationID: request.OperationID, State: state, Generation: request.ExpectedGeneration}, nil
	}
	return DispatchOutcome{Schema: Schema, Kind: LeaseDispatchKind, TunnelID: request.TunnelID, OperationID: request.OperationID, State: "accepted", Generation: request.ExpectedGeneration}, nil
}

type uncertainDispatchError struct{}

func (uncertainDispatchError) Error() string          { return "dispatch outcome is uncertain" }
func (uncertainDispatchError) UncertainOutcome() bool { return true }

type attachmentReadinessFake struct {
	err   error
	calls int
}

func (f *attachmentReadinessFake) RequireLeaseAttachmentReady(_ context.Context, accountID, tunnelID, operationID, ownerMachineID, ownerSessionID string) error {
	f.calls++
	if accountID == "" || tunnelID == "" || operationID == "" || ownerMachineID == "" || ownerSessionID == "" {
		return errors.New("incomplete attachment binding")
	}
	return f.err
}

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
		EndpointDomain: "tunnel.example.test", CursorKey: []byte(strings.Repeat("k", 32)),
		LeaseDuration: 30 * time.Minute, MaxLease: 2 * time.Hour, OwnerGrace: 20 * time.Second,
		AttachmentReadiness: &attachmentReadinessFake{},
		Now:                 func() time.Time { return now }, Random: &incrementingReader{},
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
	request.Actor.MachineID = machine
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
	if !regexp.MustCompile(`^https://[a-z]+-[a-z]+-[a-z]+-[0-9]{4}[.]tunnel[.]example[.]test$`).MatchString(result.Tunnel.Endpoint) {
		t.Fatalf("endpoint = %q", result.Tunnel.Endpoint)
	}
	if result.Tunnel.State != "allocating" || result.Operation.State != "running" {
		t.Fatalf("initial lifecycle = %#v operation=%#v", result.Tunnel, result.Operation)
	}
	if result.ETag == "" || strings.Contains(result.ETag, "machine") {
		t.Fatalf("etag leaked unexpected data: %q", result.ETag)
	}
	if len(fake.createInput) != 1 || fake.createInput[0].Endpoint == "" {
		t.Fatalf("create input missing endpoint: %#v", fake.createInput)
	}
}

// pb preview --host-header: the Host the origin receives is stored with the lease (lower case), shown on its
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

func TestTemporaryTunnelShowsItsDomains(t *testing.T) {
	fake := newTunnelLeaseFake()
	for _, id := range []string{"tun_1", "tun_2"} {
		fake.leases["acct_1:"+id] = tunnelstore.TunnelLeaseRecord{LeasedTunnel: dbsqlc.LeasedTunnel{ID: id, AccountID: "acct_1", TerminalState: "active"}}
	}
	service := testTunnelLeaseService(t, fake, time.Now().UTC())
	service.domains = leaseDomainsFake{"tun_1": {{Hostname: "*.apps.example.test"}}}
	result, err := service.Get(context.Background(), browserRequest(), "tun_1")
	if err != nil || len(result.Tunnel.Domains) != 1 || result.Tunnel.Domains[0].Hostname != "*.apps.example.test" {
		t.Fatalf("domains = %#v, %v", result.Tunnel.Domains, err)
	}
	if result, err = service.Get(context.Background(), browserRequest(), "tun_2"); err != nil || result.Tunnel.Domains == nil || len(result.Tunnel.Domains) != 0 {
		t.Fatalf("no domains = %#v, %v; want an empty list", result.Tunnel.Domains, err)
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
	if stopped, err := service.Stop(context.Background(), browserRequest(), created.Tunnel.ID, MutationRequest{ExpectedGeneration: 1, IdempotencyKey: "stop_browser"}); err != nil || stopped.Tunnel.State != "stopped" {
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
	if created.Tunnel.UserDeadline == nil || !created.Tunnel.UserDeadline.Equal(deadline) || !created.Tunnel.LeaseDeadline.Equal(deadline) {
		t.Fatalf("deadline projection = %#v", created.Tunnel)
	}
	renewed, err := service.Renew(context.Background(), machineRequest("machine_1"), created.Tunnel.ID, "session_1")
	if err != nil {
		t.Fatal(err)
	}
	if renewed.Tunnel.LeaseDeadline.After(deadline) || renewed.Tunnel.State != "allocating" {
		t.Fatalf("renewal exceeded deadline: %#v", renewed.Tunnel)
	}
	stopped, err := service.Stop(context.Background(), machineRequest("machine_1"), created.Tunnel.ID, MutationRequest{ExpectedGeneration: 1, IdempotencyKey: "stop_1"})
	if err != nil {
		t.Fatal(err)
	}
	if stopped.Tunnel.State != "stopped" || stopped.Tunnel.EdgeState != "down" || stopped.Tunnel.AllocationState != "released" {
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
	if !second.Replayed || first.Tunnel.ID != second.Tunnel.ID || first.Tunnel.Endpoint != second.Tunnel.Endpoint || len(fake.createInput) != 2 {
		t.Fatalf("replay = %#v create calls=%d", second, len(fake.createInput))
	}
}

func TestCreateDispatchesBrowserOnceAndReplayDoesNotDuplicateHostSession(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	dispatcher := &recordingDispatcher{}
	service := testTunnelLeaseService(t, fake, now)
	service.ConfigureDispatcher(dispatcher)
	input := createInput("machine_1")
	first, err := service.Create(context.Background(), browserRequest(), input)
	if err != nil {
		t.Fatal(err)
	}
	// Presentation can hide the managed URL while activation retains its
	// original endpoint identity for idempotent daemon dispatch.
	lease := fake.leases["acct_1:"+first.Tunnel.ID]
	hiddenEndpoint := ""
	lease.PublicEndpoint = &hiddenEndpoint
	lease.EdgeMode = tunnelstore.EdgeModeSelfhost
	fake.leases["acct_1:"+first.Tunnel.ID] = lease
	second, err := service.Create(context.Background(), browserRequest(), input)
	if err != nil {
		t.Fatal(err)
	}
	if second.Tunnel.Endpoint != "" || second.Tunnel.EndpointState != EndpointCustomDomainNotReady || first.Tunnel.EndpointState != EndpointReady {
		t.Fatal("API replay exposed managed URL despite selfhost projection")
	}
	if !second.Replayed || first.Tunnel.ID != second.Tunnel.ID || first.Operation.ID != second.Operation.ID {
		t.Fatalf("replay changed durable identity: first=%#v second=%#v", first, second)
	}
	if len(dispatcher.calls) != 2 || len(dispatcher.sessions) != 1 {
		t.Fatalf("dispatch calls=%d host sessions=%d, want two idempotent deliveries and one session", len(dispatcher.calls), len(dispatcher.sessions))
	}
	if dispatcher.calls[0].RequestHash != dispatcher.calls[1].RequestHash || dispatcher.calls[0].OperationID != dispatcher.calls[1].OperationID {
		t.Fatalf("replay changed dispatch binding: first=%#v second=%#v", dispatcher.calls[0], dispatcher.calls[1])
	}
}

func TestCreateDispatchesOwnerMachineRequestToStableHostRuntime(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	dispatcher := &recordingDispatcher{}
	service := testTunnelLeaseService(t, fake, now)
	service.ConfigureDispatcher(dispatcher)
	created, err := service.Create(context.Background(), machineRequest("machine_1"), createInput("machine_1"))
	if err != nil {
		t.Fatal(err)
	}
	if len(dispatcher.calls) != 1 || len(dispatcher.sessions) != 1 {
		t.Fatalf("owner machine dispatch calls=%d host sessions=%d, want one stable-host delivery", len(dispatcher.calls), len(dispatcher.sessions))
	}
	if dispatcher.calls[0].TunnelID != created.Tunnel.ID || dispatcher.calls[0].OperationID != created.Operation.ID || dispatcher.calls[0].OwnerMachineID != "machine_1" {
		t.Fatalf("owner machine dispatch binding = %#v", dispatcher.calls[0])
	}
}

func TestCreateRetriesSameLeaseAfterUncertainDispatchAndRejectsHashMismatch(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	dispatcher := &recordingDispatcher{nextError: uncertainDispatchError{}}
	service := testTunnelLeaseService(t, fake, now)
	service.ConfigureDispatcher(dispatcher)
	input := createInput("machine_1")
	_, err := service.Create(context.Background(), browserRequest(), input)
	if err == nil || !dispatchErrorUncertain(err) {
		t.Fatalf("first dispatch error = %v, want uncertain outcome", err)
	}
	if fake.uncertainCalls != 1 || len(dispatcher.calls) != 1 {
		t.Fatalf("uncertain bookkeeping calls=%d dispatches=%d", fake.uncertainCalls, len(dispatcher.calls))
	}
	tunnelID, operationID := dispatcher.calls[0].TunnelID, dispatcher.calls[0].OperationID
	retry, err := service.Create(context.Background(), browserRequest(), input)
	if err != nil {
		t.Fatal(err)
	}
	if !retry.Replayed || retry.Tunnel.ID != tunnelID || retry.Operation.ID != operationID || len(dispatcher.calls) != 2 {
		t.Fatalf("uncertain retry = %#v dispatches=%d", retry, len(dispatcher.calls))
	}
	input.Target.Address = "127.0.0.1:4000"
	if _, err := service.Create(context.Background(), browserRequest(), input); !errors.Is(err, tunnelstore.ErrIdempotencyConflict) {
		t.Fatalf("mismatched replay = %v, want idempotency conflict", err)
	}
}

type expiringDispatcher struct{ expire context.CancelFunc }

func (d expiringDispatcher) Dispatch(context.Context, DispatchRequest) (DispatchOutcome, error) {
	d.expire()
	return DispatchOutcome{}, uncertainDispatchError{}
}

// The dispatch timeout is the request's own deadline: storing the uncertain outcome must not use that context.
func TestCreateRecordsUncertainDispatchAfterRequestContextEnded(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service.ConfigureDispatcher(expiringDispatcher{expire: cancel})
	if _, err := service.Create(ctx, browserRequest(), createInput("machine_1")); err == nil {
		t.Fatal("uncertain dispatch returned nil")
	}
	if fake.uncertainCalls != 1 || fake.uncertainCtxErr != nil {
		t.Fatalf("marker calls=%d context error=%v, want one call with a live context", fake.uncertainCalls, fake.uncertainCtxErr)
	}
	if fake.uncertainBudget <= 0 || fake.uncertainBudget > dispatchRecordTimeout {
		t.Fatalf("marker budget = %v, want at most %v", fake.uncertainBudget, dispatchRecordTimeout)
	}
}

func TestCreatePreservesDispatchAndUncertainMarkerFailures(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	dispatchCause := errors.New("remote connection reset")
	markerCause := errors.New("uncertain marker storage failed")
	fake.uncertainErr = markerCause
	dispatcher := &recordingDispatcher{nextError: errors.Join(uncertainDispatchError{}, dispatchCause)}
	service := testTunnelLeaseService(t, fake, now)
	service.ConfigureDispatcher(dispatcher)
	_, err := service.Create(context.Background(), browserRequest(), createInput("machine_1"))
	if err == nil || !dispatchErrorUncertain(err) || !errors.Is(err, dispatchCause) || !errors.Is(err, markerCause) {
		t.Fatalf("dispatch and uncertainty-marker causes were not both preserved: %v", err)
	}
	if fake.uncertainCalls != 1 || fake.readyCalls != 0 {
		t.Fatalf("uncertain marker calls=%d readiness writes=%d", fake.uncertainCalls, fake.readyCalls)
	}
}

func TestCreateKnownDispatchFailureUsesPersistedOriginDownState(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	dispatcher := &recordingDispatcher{nextState: "failed"}
	service := testTunnelLeaseService(t, fake, now)
	service.ConfigureDispatcher(dispatcher)

	if _, err := service.Create(context.Background(), browserRequest(), createInput("machine_1")); err == nil {
		t.Fatal("known dispatch failure returned nil")
	}
	if len(fake.readyInputs) != 1 {
		t.Fatalf("known dispatch failure readiness updates = %d, want one", len(fake.readyInputs))
	}
	if got := fake.readyInputs[0].OriginState; got != "down" {
		t.Fatalf("persisted origin state = %q, want internal down state", got)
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

func TestObserveReadinessCompletesProjectionAndReconcileMapsTerminalStates(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	created, err := service.Create(context.Background(), browserRequest(), createInput("machine_1"))
	if err != nil {
		t.Fatal(err)
	}
	ready, err := service.ObserveReadiness(context.Background(), browserRequest(), created.Tunnel.ID, 1, "ready", "ready", "ready")
	if err != nil {
		t.Fatal(err)
	}
	if ready.Tunnel.State != "ready" || ready.Tunnel.OriginState != "ready" || fake.readyCalls != 1 {
		t.Fatalf("ready projection = %#v calls=%d", ready.Tunnel, fake.readyCalls)
	}
	fake.reconcile = tunnelstore.ReconcileTunnelLeasesV1Result{
		Expired:   []tunnelstore.TunnelLeaseRecord{{LeasedTunnel: dbsqlc.LeasedTunnel{ID: "prv_exp", AccountID: "acct_1", ActorID: "user_1", OwnerMachineID: "m", OwnerSessionID: "s", OwnerSessionKind: "foreground", TargetScheme: "http", TargetAddress: "127.0.0.1:3000", AccessMode: "public", Endpoint: "https://exp.tunnel.example.test", LeaseDeadline: now.Add(-time.Minute), AllocationState: "released", EdgeState: "released", OriginState: "unknown", TerminalState: "expired", CreatedAt: now.Add(-time.Hour), LastRenewedAt: now.Add(-time.Hour), Generation: 2}}},
		OwnerLost: []tunnelstore.TunnelLeaseRecord{{LeasedTunnel: dbsqlc.LeasedTunnel{ID: "prv_lost", AccountID: "acct_1", ActorID: "user_1", OwnerMachineID: "m", OwnerSessionID: "s", OwnerSessionKind: "foreground", TargetScheme: "http", TargetAddress: "127.0.0.1:3000", AccessMode: "private", Endpoint: "https://lost.tunnel.example.test", LeaseDeadline: now.Add(time.Hour), AllocationState: "released", EdgeState: "released", OriginState: "down", TerminalState: "owner_lost", CreatedAt: now.Add(-time.Hour), LastRenewedAt: now.Add(-time.Hour), Generation: 3}}},
	}
	reconciled, err := service.Reconcile(context.Background(), "worker_1", "cor_reconcile", "req_reconcile")
	if err != nil {
		t.Fatal(err)
	}
	if reconciled.Expired[0].State != "expired" || reconciled.Expired[0].EdgeState != "down" || reconciled.OwnerLost[0].State != "owner_disconnected" || reconciled.OwnerLost[0].OriginState != "unavailable" {
		t.Fatalf("reconciliation projection = %#v", reconciled)
	}
	// A terminal lease shows no endpoint: endpoint_state ended, endpoint empty (report: they said ready).
	for _, ended := range []Tunnel{reconciled.Expired[0], reconciled.OwnerLost[0]} {
		if ended.EndpointState != EndpointEnded || ended.Endpoint != "" {
			t.Fatalf("terminal lease %s: endpoint_state %q, endpoint %q; want ended and none", ended.ID, ended.EndpointState, ended.Endpoint)
		}
	}
}

func TestObserveMachineReadinessRequiresOwnerAndReplaysAfterUncertainResponse(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	created, err := service.Create(context.Background(), browserRequest(), createInput("machine_1"))
	if err != nil {
		t.Fatal(err)
	}
	blocked := &attachmentReadinessFake{err: errors.New("edge is not ready")}
	service.attachmentReadiness = blocked
	if _, err := service.ObserveMachineReadiness(context.Background(), machineRequest("machine_1"), created.Tunnel.ID, created.Operation.ID, "machine_1", "session_1", created.ETag, 1, "ready", "ready", "ready"); !errors.Is(err, ErrAttachmentNotReady) || blocked.calls != 1 || fake.readyCalls != 0 {
		t.Fatalf("attachment readiness gate error=%v calls=%d lease_mutations=%d", err, blocked.calls, fake.readyCalls)
	}
	service.attachmentReadiness = &attachmentReadinessFake{}
	ready, err := service.ObserveMachineReadiness(context.Background(), machineRequest("machine_1"), created.Tunnel.ID, created.Operation.ID, "machine_1", "session_1", created.ETag, 1, "ready", "ready", "ready")
	if err != nil {
		t.Fatal(err)
	}
	if ready.Tunnel.State != "ready" || ready.ETag == created.ETag || fake.readyCalls != 1 {
		t.Fatalf("first readiness = %#v calls=%d", ready, fake.readyCalls)
	}
	// The host may not know whether the first response reached it. Reusing the
	// same operation/body with the old strong ETag returns the already-ready
	// projection rather than incorrectly producing a generation conflict.
	replayed, err := service.ObserveMachineReadiness(context.Background(), machineRequest("machine_1"), created.Tunnel.ID, created.Operation.ID, "machine_1", "session_1", created.ETag, 1, "ready", "ready", "ready")
	if err != nil || replayed.ETag != ready.ETag || fake.readyCalls != 1 {
		t.Fatalf("readiness replay = %#v err=%v calls=%d", replayed, err, fake.readyCalls)
	}
	if _, err := service.ObserveMachineReadiness(context.Background(), machineRequest("machine_2"), created.Tunnel.ID, created.Operation.ID, "machine_1", "session_1", created.ETag, 1, "ready", "ready", "ready"); !errors.Is(err, ErrOwnerDenied) {
		t.Fatalf("different owner machine error = %v", err)
	}
	if _, err := service.ObserveMachineReadiness(context.Background(), machineRequest("machine_1"), created.Tunnel.ID, created.Operation.ID, "machine_1", "other_session", created.ETag, 1, "ready", "ready", "ready"); !errors.Is(err, ErrOwnerDenied) {
		t.Fatalf("different owner session error = %v", err)
	}
	if _, err := service.ObserveMachineReadiness(context.Background(), machineRequest("machine_1"), created.Tunnel.ID, created.Operation.ID, "machine_1", "session_1", created.ETag, 1, "ready", "ready", "unavailable"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("non-ready lifecycle error = %v", err)
	}
}

func TestNewServiceRejectsInvalidEndpointDomainAndCursorKey(t *testing.T) {
	fake := newTunnelLeaseFake()
	_, err := NewService(fake, Config{EndpointDomain: "https://bad.example", CursorKey: []byte(strings.Repeat("k", 32))})
	if err == nil {
		t.Fatal("accepted endpoint URL instead of host")
	}
	_, err = NewService(fake, Config{EndpointDomain: "tunnel.example", CursorKey: []byte("short")})
	if err == nil {
		t.Fatal("accepted short cursor key")
	}
}

func TestLeaseCursorIsBounded(t *testing.T) {
	codec, err := newCursorCodec([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := codec.Encode(leaseCursor{AccountID: "acct_1", ID: strings.Repeat("x", 2000), CreatedAt: time.Now().UTC()}); !errors.Is(err, tunnelapi.ErrInvalidCursor) {
		t.Fatalf("oversized cursor payload error = %v", err)
	}
	if _, err := codec.Decode(strings.Repeat("x", maxLeaseCursorEncoded+1), "acct_1"); !errors.Is(err, tunnelapi.ErrInvalidCursor) {
		t.Fatalf("oversized cursor error = %v", err)
	}
}

func TestLeaseCursorRejectsTunnelCursorAndUnknownFields(t *testing.T) {
	key := []byte(strings.Repeat("k", 32))
	codec, err := newCursorCodec(key)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	// A cursor of the same key, account, time and id without the resource kind belongs to another list.
	tunnelPayload, err := json.Marshal(struct {
		Version   int       `json:"version"`
		AccountID string    `json:"account_id"`
		CreatedAt time.Time `json:"created_at"`
		ID        string    `json:"id"`
	}{1, "acct_1", now, "prv_1"})
	if err != nil {
		t.Fatal(err)
	}
	tunnelMAC := hmac.New(sha256.New, key)
	_, _ = tunnelMAC.Write(tunnelPayload)
	tunnelCursor := base64.RawURLEncoding.EncodeToString(tunnelPayload) + "." + base64.RawURLEncoding.EncodeToString(tunnelMAC.Sum(nil))
	if _, err := codec.Decode(tunnelCursor, "acct_1"); !errors.Is(err, tunnelapi.ErrInvalidCursor) {
		t.Fatalf("accepted tunnel cursor: %v", err)
	}

	leasePayload, err := json.Marshal(struct {
		Version   int       `json:"version"`
		Kind      string    `json:"kind"`
		AccountID string    `json:"account_id"`
		CreatedAt time.Time `json:"created_at"`
		ID        string    `json:"id"`
		Extra     string    `json:"extra"`
	}{1, Kind, "acct_1", now, "prv_1", "reject"})
	if err != nil {
		t.Fatal(err)
	}
	leaseMAC := hmac.New(sha256.New, key)
	_, _ = leaseMAC.Write(leasePayload)
	unknownFieldCursor := base64.RawURLEncoding.EncodeToString(leasePayload) + "." + base64.RawURLEncoding.EncodeToString(leaseMAC.Sum(nil))
	if _, err := codec.Decode(unknownFieldCursor, "acct_1"); !errors.Is(err, tunnelapi.ErrInvalidCursor) {
		t.Fatalf("accepted temporary tunnel cursor with unknown field: %v", err)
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
	if created.Tunnel.AccountID != "acct_1" || created.Tunnel.ActorID != "user_1" || created.Tunnel.LeaseDeadline.After(now.Add(5*time.Minute)) {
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
	if renewed.Tunnel.AccountID != "acct_1" || renewed.Tunnel.LeaseDeadline.After(now.Add(5*time.Minute)) {
		t.Fatal("renewal stole ownership or exceeded revocation bound")
	}
	fake.owners["acct_1:machine_1"] = false
	if _, err = service.Renew(context.Background(), proof, created.Tunnel.ID, "session_1"); !errors.Is(err, tunnelstore.ErrOwnerNotFound) {
		t.Fatalf("revoked member renewal: %v", err)
	}
	other := proof
	other.Actor.MachineID = "machine_other"
	if _, err = service.Get(context.Background(), other, created.Tunnel.ID); !errors.Is(err, ErrOwnerDenied) {
		t.Fatalf("other machine accessed lease: %v", err)
	}
	if _, err = service.Get(context.Background(), proof, created.Tunnel.ID); err != nil {
		t.Fatalf("target cannot read revoked lease for cleanup: %v", err)
	}
}

func TestSharedManagerReadsAndStopsExistingLeaseWithoutRenewing(t *testing.T) {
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
	view, err := service.Get(context.Background(), manager, created.Tunnel.ID)
	if err != nil || view.Tunnel.AccountID != "acct_1" {
		t.Fatalf("manager read account=%q err=%v", view.Tunnel.AccountID, err)
	}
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

// The account a temporary tunnel belongs to may open or close it; someone who manages it for them may only close it, because
// opening it to more people shares that person's app. Public repeats the machine check every renewal makes, and the
// owner machine's own proof never changes who can open a temporary tunnel.
func TestSetAccessOpensOnlyForTheOwnerAndClosesForAManager(t *testing.T) {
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
	ctx, id := context.Background(), created.Tunnel.ID
	owner, manager := browserRequest(), browserRequest()
	manager.Actor.AccountID, manager.Actor.ActorID, manager.Actor.MachineID = "member", "member", "cli_session"
	fake.shared["member:machine_1"] = true

	if _, err := service.SetAccess(ctx, manager, id, "team"); !errors.Is(err, ErrAccessOwnerOnly) {
		t.Fatalf("a manager opened someone else's temporary tunnel to the team: %v", err)
	}
	result, err := service.SetAccess(ctx, owner, id, "team")
	if err != nil || result.Tunnel.AccessMode != "team" || result.ETag != created.ETag {
		t.Fatalf("owner opens to the team: mode=%q etag=%q err=%v", result.Tunnel.AccessMode, result.ETag, err)
	}
	if result, err = service.SetAccess(ctx, manager, id, "private"); err != nil || result.Tunnel.AccessMode != "private" {
		t.Fatalf("manager closes: mode=%q err=%v", result.Tunnel.AccessMode, err)
	}
	fake.owners["acct_1:machine_1"] = false // the machine may no longer publish for this account
	if _, err := service.SetAccess(ctx, owner, id, "public"); err == nil {
		t.Fatal("a temporary tunnel became public on a machine that may not publish it")
	}
	fake.owners["acct_1:machine_1"] = true
	if result, err = service.SetAccess(ctx, owner, id, "public"); err != nil || result.Tunnel.AccessMode != "public" {
		t.Fatalf("owner publishes: mode=%q err=%v", result.Tunnel.AccessMode, err)
	}
	for _, mode := range []string{"", "Public", "everyone"} {
		if _, err := service.SetAccess(ctx, owner, id, mode); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("mode %q: %v", mode, err)
		}
	}
	host := owner
	host.Actor.HostID = "machine_1"
	if _, err := service.SetAccess(ctx, host, id, "private"); err == nil {
		t.Fatal("a machine proof changed who can open a temporary tunnel")
	}
	for key, lease := range fake.leases {
		lease.TargetScheme, lease.TargetAddress, lease.AccessMode = "tcp", "127.0.0.1:5432", "private"
		fake.leases[key] = lease
	}
	if _, err := service.SetAccess(ctx, owner, id, "public"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("a TCP temporary tunnel became public: %v", err)
	}
}

func (f *tunnelLeaseFake) SetLeaseAccessV1(_ context.Context, input tunnelstore.SetLeaseAccessV1Input) (tunnelstore.TunnelLeaseRecord, error) {
	key := input.AccountID + ":" + input.TunnelID
	lease, ok := f.leases[key]
	if !ok {
		return tunnelstore.TunnelLeaseRecord{}, tunnelstore.ErrNotFound
	}
	lease.AccessMode = input.AccessMode
	f.leases[key] = lease
	return lease, nil
}

func TestCreateOwnerSessionKindBindsIdentityAndDispatch(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	dispatcher := &recordingDispatcher{}
	service.ConfigureDispatcher(dispatcher)
	input := createInput("machine_1")
	input.OwnerSessionKind = "local_lease"
	result, err := service.Create(context.Background(), browserRequest(), input)
	if err != nil {
		t.Fatal(err)
	}
	if result.Tunnel.OwnerSessionKind != "local_lease" || len(dispatcher.calls) != 1 || dispatcher.calls[0].OwnerSessionKind != "local_lease" {
		t.Fatal("local lease kind lost before signed dispatch")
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

func (*leaseCycleError) Error() string   { panic("private error text must not be evaluated") }
func (e *leaseCycleError) Unwrap() error { return e }

type leaseKnownDispatchFailure struct{ cause error }

func (*leaseKnownDispatchFailure) Error() string          { return "tunnel dispatch failed" }
func (e *leaseKnownDispatchFailure) Unwrap() error        { return e.cause }
func (*leaseKnownDispatchFailure) UncertainOutcome() bool { return false }

func TestLeaseDispatchUncertaintyPreservesIndependentFailure(t *testing.T) {
	known := &leaseKnownDispatchFailure{cause: syscall.EIO}
	var typedNil *leaseKnownDispatchFailure
	for _, test := range []struct {
		name      string
		err       error
		uncertain bool
	}{
		{"known owner", fmt.Errorf("wrapped: %w", known), false},
		{"known with independent IO", errors.Join(known, syscall.EIO), true},
		{"unknown", syscall.EIO, true},
		{"cycle", &leaseCycleError{}, true},
		{"typed nil", typedNil, true},
		{"known rejection", fmt.Errorf("wrapped: %w", ErrDispatchFailed), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := dispatchErrorUncertain(test.err); got != test.uncertain {
				t.Fatalf("uncertain = %v, want %v", got, test.uncertain)
			}
		})
	}

	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, time.Now().UTC())
	mixed := errors.Join(known, syscall.EIO)
	dispatcher := &recordingDispatcher{nextError: mixed}
	service.ConfigureDispatcher(dispatcher)
	input := createInput("machine_1")
	_, err := service.Create(context.Background(), browserRequest(), input)
	if !errors.Is(err, syscall.EIO) || fake.uncertainCalls != 1 || fake.readyCalls != 0 {
		t.Fatal("independent failure was consumed or marked known failed")
	}
	firstOperation := dispatcher.calls[0].OperationID
	if _, err := service.Create(context.Background(), browserRequest(), input); err != nil {
		t.Fatal(err)
	}
	if len(dispatcher.calls) != 2 || dispatcher.calls[1].OperationID != firstOperation || len(dispatcher.sessions) != 1 {
		t.Fatal("uncertain retry created a second operation")
	}
}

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

func TestLeaseReadinessWaitsForManagedDNS(t *testing.T) {
	row := tunnelstore.TunnelLeaseRecord{LeasedTunnel: dbsqlc.LeasedTunnel{Endpoint: "https://tunnel.example.test", TerminalState: "active", AllocationState: "ready", EdgeState: "ready", OriginState: "ready"}, ManagedRoutePending: true}
	if got := leaseView(row); got.State != "connecting" || got.EdgeState != "pending" || got.Endpoint != row.Endpoint {
		t.Fatal("unpublished temporary tunnel reported ready")
	}
	row.ManagedRoutePending = false
	if got := leaseView(row); got.State != "ready" || got.EdgeState != "ready" {
		t.Fatal("verified publication did not become ready")
	}
	row.ManagedRoutePending = true
	row.TerminalState = "stopped"
	if got := leaseView(row); got.State != "stopped" {
		t.Fatal("DNS pending hid explicit stop")
	}
}

func TestLeaseReportsAStoppedLocalAppAsOriginUnavailable(t *testing.T) {
	row := tunnelstore.TunnelLeaseRecord{LeasedTunnel: dbsqlc.LeasedTunnel{Endpoint: "https://tunnel.example.test", TerminalState: "active", AllocationState: "ready", EdgeState: "ready", OriginState: "down"}}
	if got := leaseView(row); got.State != "origin_unavailable" || got.OriginState != "unavailable" || got.EdgeState != "ready" {
		t.Fatalf("stopped app view = state %q origin %q edge %q", got.State, got.OriginState, got.EdgeState)
	}
	row.OriginState = "ready"
	if got := leaseView(row); got.State != "ready" || got.OriginState != "ready" {
		t.Fatalf("recovered app view = state %q origin %q", got.State, got.OriginState)
	}
	// Before the edge is ready a missing origin is still just connecting.
	row.EdgeState, row.OriginState = "pending", "down"
	if got := leaseView(row); got.State != "connecting" {
		t.Fatalf("pending edge with a down origin = %q, want connecting", got.State)
	}
	row.EdgeState, row.TerminalState = "ready", "stopped"
	if got := leaseView(row); got.State != "stopped" {
		t.Fatal("a down origin hid an explicit stop")
	}
	if !validDispatchState("origin_unavailable", "ready", "ready", "unavailable") {
		t.Fatal("a lease with a stopped app cannot be dispatched to its host")
	}
}

func TestHostReportsItsLocalAppDownAndBack(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fake := newTunnelLeaseFake()
	fake.owners["acct_1:machine_1"] = true
	service := testTunnelLeaseService(t, fake, now)
	service.attachmentReadiness = &attachmentReadinessFake{}
	created, err := service.Create(context.Background(), browserRequest(), createInput("machine_1"))
	if err != nil {
		t.Fatal(err)
	}
	observe := func(etag string, origin string) LeaseResult {
		t.Helper()
		result, err := service.ObserveMachineReadiness(context.Background(), machineRequest("machine_1"), created.Tunnel.ID, created.Operation.ID, "machine_1", "session_1", etag, generationFromETag(etag), "ready", "ready", origin)
		if err != nil {
			t.Fatalf("origin %s: %v", origin, err)
		}
		return result
	}
	ready := observe(created.ETag, "ready")
	down := observe(ready.ETag, "down")
	if down.Tunnel.State != "origin_unavailable" || down.Tunnel.OriginState != "unavailable" || down.Tunnel.EdgeState != "ready" {
		t.Fatalf("stopped app = state %q origin %q edge %q", down.Tunnel.State, down.Tunnel.OriginState, down.Tunnel.EdgeState)
	}
	back := observe(down.ETag, "ready")
	if back.Tunnel.State != "ready" || back.Tunnel.OriginState != "ready" {
		t.Fatalf("recovered app = state %q origin %q", back.Tunnel.State, back.Tunnel.OriginState)
	}
	for _, invalid := range []string{"unavailable", "degraded", "unknown", ""} {
		if _, err := service.ObserveMachineReadiness(context.Background(), machineRequest("machine_1"), created.Tunnel.ID, created.Operation.ID, "machine_1", "session_1", back.ETag, generationFromETag(back.ETag), "ready", "ready", invalid); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("origin %q accepted from the host: %v", invalid, err)
		}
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
	if err != nil || !renewed.Tunnel.LeaseDeadline.After(created.Tunnel.LeaseDeadline.Add(-time.Second)) {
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

// A first page that is not full is every temporary tunnel, so the total needs no count query; a full page or a later page still counts.
func TestListCountsOnlyWhenThePageDoesNotHoldEverything(t *testing.T) {
	fake := newTunnelLeaseFake()
	for _, id := range []string{"prv_1", "prv_2"} {
		fake.leases["acct_1:"+id] = tunnelstore.TunnelLeaseRecord{LeasedTunnel: dbsqlc.LeasedTunnel{ID: id, AccountID: "acct_1", Endpoint: "https://" + id + ".tunnel.example.test", CreatedAt: time.Date(2026, 8, 30, 11, 0, 0, 0, time.UTC)}}
	}
	service := testTunnelLeaseService(t, fake, time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC))
	page, err := service.List(context.Background(), browserRequest(), "", 5)
	if err != nil || page.Total != 2 || len(page.Items) != 2 || fake.countCalls != 0 {
		t.Fatalf("complete first page total=%d items=%d counts=%d err=%v", page.Total, len(page.Items), fake.countCalls, err)
	}
	page, err = service.List(context.Background(), browserRequest(), "", 1)
	if err != nil || page.Total != 2 || len(page.Items) != 1 || page.NextCursor == "" || fake.countCalls != 1 {
		t.Fatalf("partial first page total=%d items=%d counts=%d err=%v", page.Total, len(page.Items), fake.countCalls, err)
	}
	if _, err = service.List(context.Background(), browserRequest(), page.NextCursor, 5); err != nil || fake.countCalls != 2 {
		t.Fatalf("later page counts=%d err=%v", fake.countCalls, err)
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
