package tunnelv1

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tunnelshared "github.com/pinksaucepasta/paperboat/shared/tunnelv1"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
)

type fakeTunnelRepository struct {
	managementOwner  string
	managementShared bool
	managementErr    error
	verifyErr        error
	createErr        error
	createErrors     []error
	createInputs     []CreateRecord
	patchErr         error
	transitionErr    error
	getErr           error
	listErr          error
	create           CreateRecord
	patch            PatchRecord
	transition       StateRecord
	tunnel           dbsqlc.Tunnel
	list             []dbsqlc.Tunnel
	createResult     MutationRecord
	patchResult      MutationRecord
	checkedLabel     string
	addressTaken     bool
	addressSelfHost  bool
	addressErr       error
	addressChanges   map[string]tunnelshared.AddressChange
	targets          map[string]RouteTarget
	stateResult      MutationRecord
	facts            HealthFacts
	factsErr         error
}

func (f *fakeTunnelRepository) VerifyHost(_ context.Context, accountID, hostID string) error {
	if f.verifyErr != nil {
		return f.verifyErr
	}
	if accountID != "acct_1" || hostID != "host_1" {
		return ErrHostNotFound
	}
	return nil
}

func (f *fakeTunnelRepository) Create(_ context.Context, input CreateRecord) (MutationRecord, error) {
	f.create = input
	f.createInputs = append(f.createInputs, input)
	if len(f.createErrors) > 0 {
		err := f.createErrors[0]
		f.createErrors = f.createErrors[1:]
		if err != nil {
			return MutationRecord{}, err
		}
	}
	if f.createErr != nil {
		return MutationRecord{}, f.createErr
	}
	if f.createResult.Tunnel.ID == "" {
		f.createResult = MutationRecord{
			Tunnel: dbsqlc.Tunnel{
				ID: input.TunnelID, AccountID: input.AccountID, Name: input.Name,
				DesiredState: DesiredActive, AccessMode: input.AccessMode, Generation: 1,
				StableEndpointID: input.StableEndpointID, StableEndpoint: input.StableEndpoint,
				CreatedByHostID: input.HostID, CreatedByActorID: input.ActorID,
				ExpiresAt: input.ExpiresAt, SummaryCode: "pending",
				SummaryTransitionedAt: testNow, CreatedAt: testNow, UpdatedAt: testNow,
			},
			Operation: testOperation(input.OperationID, input.TunnelID, "connecting", "running", "changed"),
			Changed:   true,
		}
	}
	return f.createResult, nil
}

func (f *fakeTunnelRepository) Get(_ context.Context, _, _ string) (dbsqlc.Tunnel, error) {
	if f.getErr != nil {
		return dbsqlc.Tunnel{}, f.getErr
	}
	return f.tunnel, nil
}

func (f *fakeTunnelRepository) List(_ context.Context, _ string, _ *ListPosition, limit int) (TunnelRows, error) {
	if f.listErr != nil {
		return TunnelRows{}, f.listErr
	}
	return TunnelRows{Rows: f.list[:min(limit, len(f.list))], More: len(f.list) > limit, Total: len(f.list)}, nil
}

func (f *fakeTunnelRepository) CountRunning(context.Context, string) (*TunnelCounts, error) {
	return &TunnelCounts{Live: len(f.list)}, f.listErr
}

func (f *fakeTunnelRepository) Patch(_ context.Context, input PatchRecord) (MutationRecord, error) {
	f.patch = input
	if f.patchErr != nil {
		return MutationRecord{}, f.patchErr
	}
	return f.patchResult, nil
}

func (f *fakeTunnelRepository) FollowServices(context.Context, string) error { return nil }

func (f *fakeTunnelRepository) SettleAddressMoves(context.Context, AddressSettleRecord) error {
	return nil
}

func (f *fakeTunnelRepository) AccessChoices(context.Context, string, string) ([]string, error) {
	return []string{AccessPrivate, AccessTeam, AccessPublic}, nil
}

func (f *fakeTunnelRepository) MakeLasting(context.Context, LastingRecord) (MutationRecord, error) {
	return MutationRecord{}, errors.New("not used")
}

func (f *fakeTunnelRepository) SettleLasting(context.Context, time.Time) error { return nil }

func (f *fakeTunnelRepository) ViewFacts(context.Context, []string, []string) (ViewFacts, error) {
	return ViewFacts{AddressChanges: f.addressChanges, Targets: f.targets}, nil
}

func (f *fakeTunnelRepository) CheckAddress(_ context.Context, _, _, label string) (AddressCheck, error) {
	f.checkedLabel = label
	host := label + ".tunnels.example.test"
	return AddressCheck{Host: host, Current: "https://"+host == f.tunnel.StableEndpoint, Free: !f.addressTaken, Fixed: f.addressSelfHost}, f.addressErr
}

func (f *fakeTunnelRepository) CheckNewAddress(_ context.Context, _, host string) (AddressCheck, error) {
	f.checkedLabel = host
	return AddressCheck{Host: host, Free: !f.addressTaken, Fixed: f.addressSelfHost}, f.addressErr
}

func (f *fakeTunnelRepository) Transition(_ context.Context, input StateRecord) (MutationRecord, error) {
	f.transition = input
	if f.transitionErr != nil {
		return MutationRecord{}, f.transitionErr
	}
	return f.stateResult, nil
}

func (f *fakeTunnelRepository) HealthFacts(context.Context, string, string, time.Time) (HealthFacts, error) {
	return f.facts, f.factsErr
}

func (f *fakeTunnelRepository) ReconcileExpired(context.Context, ExpiryRecord) ([]MutationRecord, error) {
	return nil, nil
}

var testNow = time.Date(2026, 8, 30, 10, 0, 0, 0, time.UTC)

func testRequest(host bool) tunnelapi.RequestContext {
	actor := tunnelapi.Actor{
		AccountID: "acct_1", ActorID: "user_1", Role: "user",
		Scopes: []string{"tunnels:read", "tunnels:write"},
	}
	if host {
		actor.MachineID = "host_1"
		actor.HostID = "host_1"
	}
	return tunnelapi.RequestContext{Actor: actor, RequestID: "req_1", CorrelationID: "corr_1"}
}

func testHash() [sha256.Size]byte {
	var hash [sha256.Size]byte
	hash[0] = 1
	return hash
}

func testOperation(id, resourceID, phase, state, outcome string) dbsqlc.Operation {
	return dbsqlc.Operation{
		ID: id, AccountID: "acct_1", ResourceID: sql.NullString{String: resourceID, Valid: resourceID != ""},
		OperationType: "tunnel.create", ResourceKind: "tunnel", Phase: phase, State: state,
		Progress: 40, Outcome: outcome, CorrelationID: "corr_1", CreatedAt: testNow, UpdatedAt: testNow,
	}
}

func testService(t *testing.T, repository *fakeTunnelRepository, newID func(prefix string) (string, error)) *Service {
	t.Helper()
	builder, err := NewEndpointBuilder("https://tunnels.example.test")
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewService(repository, Config{
		EndpointBuilder: builder,
		CursorKey:       bytes.Repeat([]byte{7}, 32), Now: func() time.Time { return testNow }, NewID: newID,
		ReservedSubdomains: []string{"www", "admin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func sequentialID() func(prefix string) (string, error) {
	var n int
	return func(prefix string) (string, error) {
		n++
		return fmt.Sprintf("%s_%d", prefix, n), nil
	}
}

func TestCreateTunnelRequiresVerifiedHostAndPersistsInitialOrigin(t *testing.T) {
	repository := &fakeTunnelRepository{}
	service := testService(t, repository, sequentialID())
	result, err := service.CreateTunnel(context.Background(), testRequest(true), CreateTunnelRequest{
		Name: "demo", Origin: OriginRequest{Scheme: "http", Address: "127.0.0.1:3000"},
		MutationInput: MutationInput{IdempotencyKey: "op_create_1", RequestHash: testHash()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if repository.create.HostID != "host_1" || repository.create.ActorID != "user_1" || repository.create.AuditActorID != "user_1" || repository.create.ActorType != "user" || repository.create.Origin.Address != "127.0.0.1:3000" {
		t.Fatalf("create record lost verified host or origin: %+v", repository.create)
	}
	if repository.create.AccessMode != AccessPublic || result.Tunnel.AccessMode != AccessPublic {
		t.Fatalf("access mode = %q, want public", result.Tunnel.AccessMode)
	}
	if result.Tunnel.StableEndpoint == "" || result.Operation.State != "running" || result.Operation.Phase != "connecting" {
		t.Fatalf("create readiness = tunnel=%+v operation=%+v", result.Tunnel, result.Operation)
	}
}

func TestCreateTunnelRejectsMissingOrForgedHost(t *testing.T) {
	service := testService(t, &fakeTunnelRepository{}, sequentialID())
	input := CreateTunnelRequest{
		Name: "demo", Origin: OriginRequest{Scheme: "http", Address: "127.0.0.1:3000"},
		MutationInput: MutationInput{IdempotencyKey: "op_create_1", RequestHash: testHash()},
	}
	if _, err := service.CreateTunnel(context.Background(), testRequest(false), input); !errors.Is(err, tunnelapi.ErrHostActorRequired) {
		t.Fatalf("missing host error = %v", err)
	}
	repository := &fakeTunnelRepository{verifyErr: ErrHostNotFound}
	service = testService(t, repository, sequentialID())
	if _, err := service.CreateTunnel(context.Background(), testRequest(true), input); !errors.Is(err, ErrHostNotFound) {
		t.Fatalf("forged/unowned host error = %v", err)
	}
	mismatched := testRequest(true)
	mismatched.Actor.MachineID = "different-machine"
	service = testService(t, &fakeTunnelRepository{}, sequentialID())
	if _, err := service.CreateTunnel(context.Background(), mismatched, input); !errors.Is(err, tunnelapi.ErrHostActorRequired) {
		t.Fatalf("mismatched host/machine error = %v", err)
	}
}

func TestCreateTunnelPropagatesIdempotencyConflict(t *testing.T) {
	repository := &fakeTunnelRepository{createErr: ErrIdempotencyConflict}
	service := testService(t, repository, sequentialID())
	_, err := service.CreateTunnel(context.Background(), testRequest(true), CreateTunnelRequest{
		Name: "demo", Origin: OriginRequest{Scheme: "https", Address: "origin.test:443"},
		MutationInput: MutationInput{IdempotencyKey: "op_create_1", RequestHash: testHash()},
	})
	if !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("idempotency error = %v", err)
	}
}

func TestMutationRejectsIDGenerationFailure(t *testing.T) {
	for _, tc := range []struct {
		name          string
		requestID     string
		correlationID string
	}{
		{name: "request ID"},
		{name: "correlation ID", requestID: "request-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cause := errors.New("private entropy source detail")
			newID := func(prefix string) (string, error) { return "", cause }
			service := testService(t, &fakeTunnelRepository{}, newID)
			name := "renamed"
			request := testRequest(false)
			request.RequestID = tc.requestID
			request.CorrelationID = tc.correlationID
			_, err := service.PatchTunnel(context.Background(), request, "tun_1", PatchTunnelRequest{
				Name: &name, MutationInput: MutationInput{ExpectedGeneration: 1, IdempotencyKey: "op_patch_1", RequestHash: testHash()},
			})
			if !errors.Is(err, cause) || errors.Is(err, ErrInvalidInput) {
				t.Fatalf("ID allocation error = %v", err)
			}
			if strings.Contains(err.Error(), cause.Error()) {
				t.Fatal("ID allocation failure exposed the underlying private error text")
			}
		})
	}
}

func TestStatusProjectsExpiryWithoutChangingDesiredIdentity(t *testing.T) {
	expires := testNow.Add(-time.Minute)
	repository := &fakeTunnelRepository{tunnel: dbsqlc.Tunnel{
		ID: "tun_1", AccountID: "acct_1", DesiredState: DesiredActive, AccessMode: AccessPrivate,
		Generation: 4, StableEndpointID: "endpoint_11111111-1111-4111-8111-111111111111", StableEndpoint: "https://11111111-1111-4111-8111-111111111111.tunnels.example.test",
		ExpiresAt: sql.NullTime{Time: expires, Valid: true}, SummaryCode: "pending",
		SummaryTransitionedAt: testNow.Add(-time.Hour), CreatedAt: testNow.Add(-time.Hour), UpdatedAt: testNow.Add(-time.Hour),
	}}
	service := testService(t, repository, sequentialID())
	status, err := service.Status(context.Background(), testRequest(false), "tun_1")
	if err != nil {
		t.Fatal(err)
	}
	if status.OverallCode != "tunnel_expired" || status.Dimensions.Route.Code != "route_expired" || status.Retrying {
		t.Fatalf("expiry status = %+v", status)
	}
	if repository.tunnel.DesiredState != DesiredActive || repository.tunnel.StableEndpointID != "endpoint_11111111-1111-4111-8111-111111111111" {
		t.Fatal("status projection changed durable desired identity")
	}
}

// Pausing another tunnel makes room for a web tunnel on Free, never for one with a TCP or UDP port, whatever its first route is.
func TestStatusOffersFreeOnlyToAWebTunnelItsPlanPaused(t *testing.T) {
	for _, c := range []struct {
		protocols []string
		offered   bool
	}{{[]string{"http", "tls"}, true}, {[]string{"tcp_private"}, true}, {[]string{"tcp"}, false}, {[]string{"http", "udp"}, false}} {
		repository := &fakeTunnelRepository{targets: map[string]RouteTarget{"tun_1": {Protocols: c.protocols}},
			tunnel: dbsqlc.Tunnel{ID: "tun_1", AccountID: "acct_1", DesiredState: DesiredPaused, PausedByPlan: true, AccessMode: AccessPublic, SummaryCode: "paused", Generation: 1}}
		status, err := testService(t, repository, sequentialID()).Status(context.Background(), testRequest(false), "tun_1")
		if err != nil {
			t.Fatal(err)
		}
		if status.Summary != "Paused: over the Free plan's limit." || !strings.Contains(status.RepairAction, "when you upgrade") || strings.Contains(status.RepairAction, "pause another") != c.offered {
			t.Errorf("%v: %s %s", c.protocols, status.Summary, status.RepairAction)
		}
	}
}

func TestStatusExplainsSelfhostDomainPrerequisite(t *testing.T) {
	repository := &fakeTunnelRepository{tunnel: dbsqlc.Tunnel{ID: "tun_1", AccountID: "acct_1", DesiredState: DesiredActive, AccessMode: AccessPrivate, SummaryCode: "custom_domain_required", Generation: 1}}
	service := testService(t, repository, sequentialID())
	status, err := service.Status(context.Background(), testRequest(false), "tun_1")
	if err != nil {
		t.Fatal(err)
	}
	if status.OverallCode != "custom_domain_required" || status.Retrying || status.Dimensions.DNS.Status != "down" || !strings.Contains(status.RepairAction, "custom domain") {
		t.Fatalf("selfhost prerequisite status = %+v", status)
	}
}

func TestOperationViewMapsUncertainToCanonicalFailure(t *testing.T) {
	operation := testOperation("op_1", "tun_1", "connecting", "uncertain", "uncertain")
	view := tunnelapi.OperationView(operation, "req_1")
	if view.State != "failed" || view.Error == nil || view.Error.Code != "operation_outcome_uncertain" || view.Error.Outcome != "uncertain" {
		t.Fatalf("uncertain operation = %+v", view)
	}
}

func TestOriginValidationAcceptsPrivateLoopbackAndIPv6(t *testing.T) {
	for _, address := range []string{"127.0.0.1:3000", "localhost:80", "origin.example.test:443", "[::1]:8080"} {
		if err := validateOriginRequest(OriginRequest{Scheme: "http", Address: address}); err != nil {
			t.Errorf("address %q rejected: %v", address, err)
		}
	}
	for _, host := range []string{"example.test", "localhost", "::1"} {
		if err := validateOriginRequest(OriginRequest{Scheme: "http", Address: "127.0.0.1:3000", HostOverride: &host}); err != nil {
			t.Errorf("host override %q rejected: %v", host, err)
		}
	}
}

// Every create and route change passes validateOriginRequest or normalizeRouteOrigin.
func TestOriginValidationRefusesBlockedAddresses(t *testing.T) {
	for _, scheme := range []string{"http", "https", "h2c", "tcp", "udp"} {
		for _, address := range []string{"169.254.169.254:80", "[fe80::1]:80", "224.0.0.1:80", "0.0.0.0:3000", "[64:ff9b::a9fe:a9fe]:80", "[::ffff:169.254.169.254]:80"} {
			if err := validateOriginRequest(OriginRequest{Scheme: scheme, Address: address}); !errors.Is(err, ErrTargetBlocked) {
				t.Errorf("create %s://%s: %v", scheme, address, err)
			}
			if _, err := normalizeRouteOrigin(RouteOriginRequest{Scheme: scheme, Address: address}); !errors.Is(err, ErrTargetBlocked) {
				t.Errorf("route %s://%s: %v", scheme, address, err)
			}
		}
		for _, address := range []string{"127.0.0.1:80", "[::1]:80", "192.168.31.20:8000", "10.0.0.5:80", "nas.example.test:80"} {
			if err := validateOriginRequest(OriginRequest{Scheme: scheme, Address: address}); err != nil {
				t.Errorf("%s://%s refused: %v", scheme, address, err)
			}
		}
	}
}

// Only a private TCP tunnel reaches another device; for the rest the edge refuses it, so it is refused when asked for.
func TestTargetOnAnotherDeviceIsRefusedUnlessPrivateTCP(t *testing.T) {
	create := func(access, scheme, address string) error {
		return ValidateCreateRequest(CreateTunnelRequest{Name: "demo", AccessMode: access, Origin: OriginRequest{Scheme: scheme, Address: address}})
	}
	for _, address := range []string{"192.168.31.20:8000", "nas.example.test:8000", "[fd00::20]:8000"} {
		for _, c := range [][2]string{{"public", "http"}, {"private", "https"}, {"team", "h2c"}, {"", "http"}, {"public", "tcp"}, {"public", "udp"}} {
			if err := create(c[0], c[1], address); !errors.Is(err, ErrTargetElsewhere) {
				t.Errorf("create %s %s://%s: %v", c[0], c[1], address, err)
			}
		}
		if err := create("private", "tcp", address); err != nil {
			t.Errorf("private tcp://%s refused: %v", address, err)
		}
		for protocol, scheme := range map[string]string{"http": "http", "tcp": "tcp", "tls": "tcp", "udp": "udp"} {
			route := dbsqlc.TunnelRoute{Protocol: protocol, OriginScheme: scheme, OriginAddress: address}
			if err := validateEffectiveRouteCandidate(dbsqlc.Tunnel{AccessMode: AccessPublic}, route); !errors.Is(err, ErrTargetElsewhere) {
				t.Errorf("%s route to %s: %v", protocol, address, err)
			}
		}
	}
	for _, address := range []string{"localhost:3000", "LOCALHOST:3000", "127.0.0.1:3000", "[::1]:3000"} {
		if err := create("public", "http", address); err != nil {
			t.Errorf("%s refused: %v", address, err)
		}
	}
	if err := create("public", "unix", "/run/app.sock"); err != nil {
		t.Errorf("unix socket refused: %v", err)
	}
}

func TestOriginValidationAcceptsH2CAndUnixSchemes(t *testing.T) {
	if err := validateOriginRequest(OriginRequest{Scheme: "h2c", Address: "127.0.0.1:3000"}); err != nil {
		t.Fatalf("h2c origin rejected: %v", err)
	}
	if err := validateOriginRequest(OriginRequest{Scheme: "unix", Address: "/tmp/paperboat.sock"}); err != nil {
		t.Fatalf("unix origin rejected: %v", err)
	}
}

func TestOriginValidationRejectsURLsMalformedPortsAndHeaderInjection(t *testing.T) {
	for _, address := range []string{
		"http://origin.test:3000", "origin.test", "origin.test:0", "origin.test:65536",
		"origin.test:080", "origin.test:not-a-port", "origin.test:3000/path", "user:pass@origin.test:3000",
		"origin.test:3000\r\nX-Injected: yes", ":3000", "[::1]",
	} {
		if err := validateOriginRequest(OriginRequest{Scheme: "http", Address: address}); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("address %q error = %v, want ErrInvalidInput", address, err)
		}
	}
	for _, host := range []string{"example.test:443", "https://example.test", "example.test/path", "example.test\r\nX-Test: yes", "-bad.test", "bad_.test"} {
		if err := validateOriginRequest(OriginRequest{Scheme: "http", Address: "127.0.0.1:3000", HostOverride: &host}); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("host override %q error = %v, want ErrInvalidInput", host, err)
		}
	}
}

func TestCreateTunnelAllowsExplicitPublicAndPrivateTCP(t *testing.T) {
	input := CreateTunnelRequest{
		Name: "tcp-demo", Origin: OriginRequest{Scheme: "tcp", Address: "127.0.0.1:5432"},
		MutationInput: MutationInput{IdempotencyKey: "op_tcp_1", RequestHash: testHash()},
	}
	service := testService(t, &fakeTunnelRepository{}, sequentialID())
	if result, err := service.CreateTunnel(context.Background(), testRequest(true), input); err != nil || result.Tunnel.AccessMode != AccessPublic {
		t.Fatalf("public TCP create = %#v, %v", result, err)
	}
	input.AccessMode = AccessPrivate
	service = testService(t, &fakeTunnelRepository{}, sequentialID())
	result, err := service.CreateTunnel(context.Background(), testRequest(true), input)
	if err != nil || result.Tunnel.AccessMode != AccessPrivate {
		t.Fatalf("private TCP create = %#v, %v", result, err)
	}
}

func TestEndpointBuilderUsesRandomWordsAndIndependentIdentity(t *testing.T) {
	builder, err := newEndpointBuilder("https://tunnels.example.test", bytes.NewReader([]byte{0, 1, 2, 0, 7, 3, 4, 5, 0x27, 0x0f}))
	if err != nil {
		t.Fatal(err)
	}
	endpointID := "endpoint_11111111-1111-4111-8111-111111111111"
	first, err := builder("original", endpointID)
	if err != nil || first != "https://agile-amber-barn-0007.tunnels.example.test" {
		t.Fatalf("first %q %v", first, err)
	}
	second, err := builder("original", endpointID)
	if err != nil || second != "https://brave-blue-beacon-9999.tunnels.example.test" {
		t.Fatalf("second %q %v", second, err)
	}
	if err = validateStableEndpointForID(first, endpointID); err != nil {
		t.Fatal(err)
	}
	if _, err = builder("original", endpointID); err == nil {
		t.Fatal("entropy failure accepted")
	}
	for _, invalidID := range []string{"tep_0123456789012345678901", "11111111-1111-4111-0111-111111111111", "11111111-1111-4111-8111-11111111111A"} {
		if _, err = builder("demo", invalidID); err == nil {
			t.Fatalf("invalid identity accepted %q", invalidID)
		}
	}
	if _, err = NewEndpointBuilder("https://" + strings.Repeat("a", 64) + ".example.test"); err == nil {
		t.Fatal("overlong base accepted")
	}
}

func TestTunnelCreationRetriesOnlyEndpointCollisions(t *testing.T) {
	for _, failure := range []error{ErrEndpointConflict, ErrNameConflict, ErrConflict} {
		repository := &fakeTunnelRepository{createErrors: []error{failure}}
		builder, err := newEndpointBuilder("https://tunnels.example.test", bytes.NewReader([]byte{0, 0, 0, 0, 1, 1, 1, 1, 0, 2}))
		if err != nil {
			t.Fatal(err)
		}
		service := testService(t, repository, sequentialID())
		service.endpoint = builder
		_, err = service.CreateTunnel(context.Background(), testRequest(true), CreateTunnelRequest{Name: "demo", Origin: OriginRequest{Scheme: "http", Address: "127.0.0.1:3000"}, MutationInput: MutationInput{IdempotencyKey: "create-retry", RequestHash: testHash()}})
		if errors.Is(failure, ErrEndpointConflict) {
			if err != nil || len(repository.createInputs) != 2 {
				t.Fatalf("collision retry %v inputs=%d", err, len(repository.createInputs))
			}
			first, second := repository.createInputs[0], repository.createInputs[1]
			if first.StableEndpoint == second.StableEndpoint || first.StableEndpointID != second.StableEndpointID || first.TunnelID != second.TunnelID || first.OperationID != second.OperationID {
				t.Fatal("retry changed identity or reused label")
			}
		} else if !errors.Is(err, failure) || len(repository.createInputs) != 1 {
			t.Fatalf("unrelated conflict retried %v", err)
		}
	}
	repository := &fakeTunnelRepository{createErr: ErrEndpointConflict}
	service := testService(t, repository, sequentialID())
	builder, _ := NewEndpointBuilder("https://tunnels.example.test")
	service.endpoint = builder
	_, err := service.CreateTunnel(context.Background(), testRequest(true), CreateTunnelRequest{Name: "demo", Origin: OriginRequest{Scheme: "http", Address: "127.0.0.1:3000"}, MutationInput: MutationInput{IdempotencyKey: "create-exhaust", RequestHash: testHash()}})
	if !errors.Is(err, ErrEndpointConflict) || len(repository.createInputs) != 8 {
		t.Fatalf("bounded collision retries %d %v", len(repository.createInputs), err)
	}
}

func TestCreateTunnelEndpointUUIDIsStableAcrossIdempotentReplay(t *testing.T) {
	repository := &fakeTunnelRepository{}
	endpointIDs := []string{
		"endpoint_11111111-1111-4111-8111-111111111111",
		"endpoint_22222222-2222-4222-8222-222222222222",
	}
	var endpointIndex int
	builder, err := NewEndpointBuilder("https://tunnels.example.test")
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewService(repository, Config{
		EndpointBuilder: builder,
		CursorKey:       bytes.Repeat([]byte{7}, 32),
		Now:             func() time.Time { return testNow },
		NewID:           sequentialID(),
		NewEndpointID: func() (string, error) {
			value := endpointIDs[endpointIndex]
			endpointIndex++
			return value, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	input := CreateTunnelRequest{
		Name: "original", Origin: OriginRequest{Scheme: "http", Address: "127.0.0.1:3000"},
		MutationInput: MutationInput{IdempotencyKey: "create-replay", RequestHash: testHash()},
	}
	first, err := service.CreateTunnel(context.Background(), testRequest(true), input)
	if err != nil {
		t.Fatal(err)
	}
	input.Name = "renamed"
	second, err := service.CreateTunnel(context.Background(), testRequest(true), input)
	if err != nil {
		t.Fatal(err)
	}
	if first.Tunnel.StableEndpointID != endpointIDs[0] || !strings.HasSuffix(first.Tunnel.StableEndpoint, ".tunnels.example.test") {
		t.Fatalf("first endpoint = %+v", first.Tunnel)
	}
	if second.Tunnel.StableEndpointID != first.Tunnel.StableEndpointID || second.Tunnel.StableEndpoint != first.Tunnel.StableEndpoint {
		t.Fatalf("replay changed durable endpoint: first=%+v second=%+v", first.Tunnel, second.Tunnel)
	}
	if repository.create.StableEndpointID != endpointIDs[1] {
		t.Fatalf("second attempt did not allocate a fresh candidate before repository replay: %q", repository.create.StableEndpointID)
	}
}

func (f *fakeTunnelRepository) ResolveManagementAccount(_ context.Context, actor, tunnel string) (string, bool, error) {
	if f.managementErr != nil {
		return "", false, f.managementErr
	}
	if f.managementOwner != "" {
		return f.managementOwner, f.managementShared, nil
	}
	return actor, false, nil
}

type defaultAccessRepository struct {
	*fakeTunnelRepository
	mode string
	err  error
}

func (r defaultAccessRepository) DefaultTunnelAccess(context.Context, string) (string, error) {
	return r.mode, r.err
}

// A tunnel created without an access mode takes the workspace policy's default; a choice wins, TCP never becomes a team
// tunnel, and an unreadable policy refuses the create instead of publishing.
func TestCreateTunnelTakesTheWorkspaceDefaultAccess(t *testing.T) {
	for _, tc := range []struct {
		name, workspace, chosen, scheme, want string
		err                                   error
	}{
		{"default", AccessPrivate, "", "http", AccessPrivate, nil},
		{"team default", AccessTeam, "", "http", AccessTeam, nil},
		{"team default on tcp", AccessTeam, "", "tcp", AccessPrivate, nil},
		{"choice wins", AccessPrivate, AccessPublic, "http", AccessPublic, nil},
		{"unreadable policy", "", "", "http", "", errors.New("policy unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeTunnelRepository{}
			service := testService(t, fake, sequentialID())
			service.repository = defaultAccessRepository{fake, tc.workspace, tc.err}
			result, err := service.CreateTunnel(context.Background(), testRequest(true), CreateTunnelRequest{
				Name: "demo", AccessMode: tc.chosen, Origin: OriginRequest{Scheme: tc.scheme, Address: "127.0.0.1:3000"},
				MutationInput: MutationInput{IdempotencyKey: "op_create_1", RequestHash: testHash()},
			})
			if tc.err != nil {
				if !errors.Is(err, tc.err) || fake.create.HostID != "" {
					t.Fatalf("err = %v, created %+v", err, fake.create)
				}
				return
			}
			if err != nil || result.Tunnel.AccessMode != tc.want {
				t.Fatalf("access = %q, err = %v, want %q", result.Tunnel.AccessMode, err, tc.want)
			}
		})
	}
}

// The production repository reads the workspace policy; without this method a private default would silently be public.
var _ interface {
	DefaultTunnelAccess(context.Context, string) (string, error)
} = (*SQLRepository)(nil)
