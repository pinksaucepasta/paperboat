package tunnelv1

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	tunnelshared "github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// fakeResourceRepository keeps service policy tests independent from
// PostgreSQL. Repository integration tests cover the SQL transaction and
// constraints; this fake makes the HTTP-facing invariants deterministic.
type fakeResourceRepository struct {
	managementOwner  string
	managementShared bool
	managementErr    error
	verifyErr        error

	listRoutes        []dbsqlc.TunnelRoute
	listRoutesErr     error
	listRoutesAccount string
	listRoutesTunnel  string
	listRoutesAfter   *ListPosition
	listRoutesLimit   int
	route             dbsqlc.TunnelRoute
	getRouteErr       error
	createRoute       RouteRecord
	createRouteResult ResourceMutationRecord
	createRouteErr    error
	patchRoute        RouteRecord
	patchRouteResult  ResourceMutationRecord
	patchRouteErr     error
	deleteRouteResult ResourceMutationRecord
	deleteRouteErr    error

	listDomains        []dbsqlc.TunnelDomain
	listDomainsErr     error
	domain             dbsqlc.TunnelDomain
	getDomainErr       error
	createDomain       DomainRecord
	createDomainResult ResourceMutationRecord
	createDomainErr    error
	deleteDomainResult ResourceMutationRecord
	deleteDomainErr    error

	tunnelLogs     []dbsqlc.ListTunnelLogsV1Row
	tunnelLogsErr  error
	previewLogs    []dbsqlc.TunnelLogEntry
	previewLogsErr error
	lastLogAccount string
	lastLogScope   string
	lastLogAfter   int64
	lastLogLimit   int
}

func (f *fakeResourceRepository) VerifyHost(context.Context, string, string) error {
	return f.verifyErr
}

func (f *fakeResourceRepository) ListResourceRoutes(_ context.Context, accountID, tunnelID string, after *ListPosition, limit int) ([]dbsqlc.TunnelRoute, error) {
	f.listRoutesAccount, f.listRoutesTunnel, f.listRoutesAfter, f.listRoutesLimit = accountID, tunnelID, after, limit
	return f.listRoutes, f.listRoutesErr
}

func (f *fakeResourceRepository) EntryRegion(context.Context, string) (EntryRegion, error) {
	return EntryRegion{Region: tunnelshared.Region{ID: "eu", Name: "Europe", Online: true}, host: "eu.tunnels.example.test"}, nil
}

func (f *fakeResourceRepository) GetResourceRoute(context.Context, string, string, string) (dbsqlc.TunnelRoute, error) {
	return f.route, f.getRouteErr
}

func (f *fakeResourceRepository) CreateResourceRoute(_ context.Context, input RouteRecord) (ResourceMutationRecord, error) {
	f.createRoute = input
	if f.createRouteResult.Route.ID == "" {
		f.createRouteResult = ResourceMutationRecord{Route: resourceRoute("rte_1", "private_tcp", "catch_all"), Operation: resourceOperation("op_1", "rte_1", "connecting", "running", "changed"), Changed: true}
	}
	return f.createRouteResult, f.createRouteErr
}

func (f *fakeResourceRepository) PatchResourceRoute(_ context.Context, input RouteRecord) (ResourceMutationRecord, error) {
	f.patchRoute = input
	if f.patchRouteResult.Route.ID == "" {
		f.patchRouteResult = ResourceMutationRecord{Route: resourceRoute("rte_1", "http", "managed"), Operation: resourceOperation("op_1", "rte_1", "connecting", "running", "changed"), Changed: true}
	}
	return f.patchRouteResult, f.patchRouteErr
}

func (f *fakeResourceRepository) DeleteResourceRoute(context.Context, RouteRecord) (ResourceMutationRecord, error) {
	if f.deleteRouteResult.Route.ID == "" {
		f.deleteRouteResult = ResourceMutationRecord{Route: resourceRoute("rte_1", "http", "managed"), Operation: resourceOperation("op_1", "rte_1", "draining", "running", "changed"), Changed: true}
	}
	return f.deleteRouteResult, f.deleteRouteErr
}

func (f *fakeResourceRepository) ListResourceDomains(context.Context, string, string, *ListPosition, int) ([]dbsqlc.TunnelDomain, error) {
	return f.listDomains, f.listDomainsErr
}

func (f *fakeResourceRepository) GetResourceDomain(context.Context, string, string, string) (dbsqlc.TunnelDomain, error) {
	return f.domain, f.getDomainErr
}

func (f *fakeResourceRepository) CreateResourceDomain(_ context.Context, input DomainRecord) (ResourceMutationRecord, error) {
	f.createDomain = input
	if f.createDomainResult.Domain.ID == "" {
		f.createDomainResult = ResourceMutationRecord{Domain: resourceDomain("dom_1", "foo.example.test", "verified", "clear"), Operation: resourceOperation("op_1", "dom_1", "connecting", "running", "changed"), Changed: true}
	}
	return f.createDomainResult, f.createDomainErr
}

func (f *fakeResourceRepository) DeleteResourceDomain(context.Context, DomainRecord) (ResourceMutationRecord, error) {
	if f.deleteDomainResult.Domain.ID == "" {
		f.deleteDomainResult = ResourceMutationRecord{Domain: resourceDomain("dom_1", "foo.example.test", "revoked", "quarantined"), Operation: resourceOperation("op_1", "dom_1", "draining", "running", "changed"), Changed: true}
	}
	return f.deleteDomainResult, f.deleteDomainErr
}

func (f *fakeResourceRepository) ListResourceTunnelLogs(_ context.Context, accountID, scopeID string, after int64, limit int) ([]dbsqlc.ListTunnelLogsV1Row, error) {
	f.lastLogAccount, f.lastLogScope, f.lastLogAfter, f.lastLogLimit = accountID, scopeID, after, limit
	return f.tunnelLogs, f.tunnelLogsErr
}

func (f *fakeResourceRepository) ListResourcePreviewLogs(_ context.Context, accountID, scopeID string, after int64, limit int) ([]dbsqlc.TunnelLogEntry, error) {
	f.lastLogAccount, f.lastLogScope, f.lastLogAfter, f.lastLogLimit = accountID, scopeID, after, limit
	return f.previewLogs, f.previewLogsErr
}

func resourceServiceForTest(t *testing.T, repo *fakeResourceRepository) *ResourceService {
	t.Helper()
	service, err := NewResourceService(repo, ResourceConfig{
		CursorKey: bytes.Repeat([]byte{9}, 32),
		Now:       func() time.Time { return testNow },
		NewID:     sequentialID(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func resourceRoute(id, protocol, matchType string) dbsqlc.TunnelRoute {
	route := dbsqlc.TunnelRoute{ID: id, TunnelID: "tun_1", Name: "route", Protocol: protocol, MatchType: matchType, OriginScheme: "http", OriginAddress: "127.0.0.1:3000", PreserveHost: true,
		TlsVerification: "not_applicable", ConnectTimeoutMs: 10000, IdleTimeoutMs: 90000, MaxConcurrentStreams: 128, DesiredState: "active", Generation: 2, CreatedAt: testNow.Add(-time.Minute), UpdatedAt: testNow}
	if matchType == "managed" {
		route.MatchHostname = sql.NullString{String: "foo.example.test", Valid: true}
	}
	if matchType == "one_label_wildcard" {
		route.WildcardSuffix = sql.NullString{String: "example.test", Valid: true}
	}
	return route
}

func resourceDomain(id, hostname, ownership, conflict string) dbsqlc.TunnelDomain {
	return dbsqlc.TunnelDomain{ID: id, AccountID: "acct_1", TunnelID: "tun_1", RouteID: "rte_1", Hostname: hostname, MatchType: "exact", OwnershipChallengeReference: "dns-challenge://dns_1", DnsTarget: "target.example.net", ObservedRecords: []byte(`[]`), CertificateStrategy: "managed", CertificateState: "pending", ConflictState: conflict, Generation: 2, CreatedAt: testNow.Add(-time.Minute), UpdatedAt: testNow}
}

func resourceOperation(id, resourceID, phase, state, outcome string) dbsqlc.Operation {
	return dbsqlc.Operation{ID: id, AccountID: "acct_1", ResourceID: sql.NullString{String: resourceID, Valid: resourceID != ""}, OperationType: "resource.mutation", ResourceKind: "connector", Phase: phase, State: state, Progress: 60, Outcome: outcome, CorrelationID: "corr_1", CreatedAt: testNow, UpdatedAt: testNow}
}

func resourceStringPtr(value string) *string {
	return &value
}

func TestResourceServiceRouteNormalizationAndCanonicalWireVocabulary(t *testing.T) {
	repo := &fakeResourceRepository{}
	service := resourceServiceForTest(t, repo)
	result, err := service.CreateRoute(context.Background(), testRequest(false), "tun_1", RouteCreateRequest{
		Name: "private", Protocol: "tcp_private", MatchType: "catch_all", Origin: RouteOriginRequest{Scheme: "tcp", Address: "127.0.0.1:5432"}, Mutation: ResourceMutationInput{IdempotencyKey: "route_1", RequestHash: testHash()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if repo.createRoute.Protocol != "private_tcp" || repo.createRoute.MatchType != "catch_all" || repo.createRoute.Hostname.Valid || repo.createRoute.WildcardSuffix.Valid || repo.createRoute.PathPrefix.Valid {
		t.Fatalf("database route projection = %+v", repo.createRoute)
	}
	if repo.createRoute.ConnectTimeoutMS != 10000 || repo.createRoute.IdleTimeoutMS != 90000 || repo.createRoute.MaxConcurrentStreams != 0 {
		t.Fatalf("default route limits = %d/%d/%d", repo.createRoute.ConnectTimeoutMS, repo.createRoute.IdleTimeoutMS, repo.createRoute.MaxConcurrentStreams)
	}
	if result.Route.Protocol != "tcp_private" || result.Route.HostMatch.Type != "catch_all" || result.Route.HostMatch.Hostname != "" {
		t.Fatalf("canonical route view = %+v", result.Route)
	}

	wildcard := "Example.COM"
	_, err = service.CreateRoute(context.Background(), testRequest(false), "tun_1", RouteCreateRequest{
		Name: "wild", Protocol: "http", MatchType: "one_label_wildcard", WildcardSuffix: wildcard, Origin: RouteOriginRequest{Scheme: "http", Address: "127.0.0.1:3000"}, Mutation: ResourceMutationInput{IdempotencyKey: "route_2", RequestHash: testHash()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if repo.createRoute.WildcardSuffix.String != "example.com" || !repo.createRoute.WildcardSuffix.Valid {
		t.Fatalf("wildcard normalization = %+v", repo.createRoute.WildcardSuffix)
	}

	badTimeout := int32(99)
	_, err = service.CreateRoute(context.Background(), testRequest(false), "tun_1", RouteCreateRequest{
		Name: "bad", Protocol: "http", MatchType: "catch_all", Origin: RouteOriginRequest{Scheme: "http", Address: "127.0.0.1:3000"}, ConnectTimeoutMS: badTimeout, Mutation: ResourceMutationInput{IdempotencyKey: "route_3", RequestHash: testHash()},
	})
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid timeout error = %v", err)
	}
}

func TestTLSRouteRequiresExactManagedHostnameAndPlainTCPOrigin(t *testing.T) {
	valid := RouteCreateRequest{Name: "postgres", Protocol: "tls", MatchType: "managed_exact", Hostname: "db.example.test", Origin: RouteOriginRequest{Scheme: "tcp", Address: "127.0.0.1:5432"}}
	got, err := normalizeRouteCreate(valid)
	if err != nil {
		t.Fatal(err)
	}
	if got.Protocol != "tls" || got.MatchType != "managed" || got.Origin.Scheme != "tcp" {
		t.Fatalf("normalized TLS route = %#v", got)
	}
	invalid := []RouteCreateRequest{
		{Name: "wild", Protocol: "tls", MatchType: "one_label_wildcard", WildcardSuffix: "example.test", Origin: valid.Origin},
		{Name: "path", Protocol: "tls", MatchType: "managed_exact", Hostname: "db.example.test", PathPrefix: resourceStringPtr("/db"), Origin: valid.Origin},
		{Name: "http", Protocol: "tls", MatchType: "managed_exact", Hostname: "db.example.test", Origin: RouteOriginRequest{Scheme: "http", Address: "127.0.0.1:5432"}},
	}
	for _, input := range invalid {
		if _, err := normalizeRouteCreate(input); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("%s error=%v, want invalid input", input.Name, err)
		}
	}
}

func TestTLSRouteManagedHostnameCannotClaimAnotherName(t *testing.T) {
	tunnel := dbsqlc.Tunnel{AccessMode: AccessPublic, StableEndpoint: "https://owned.example.test"}
	base := dbsqlc.TunnelRoute{Protocol: "tls", MatchType: "managed", MatchHostname: sql.NullString{String: "owned.example.test", Valid: true}, OriginScheme: "tcp", TlsVerification: "not_applicable", ProxyProtocol: "off"}
	if err := validateEffectiveRouteCandidate(tunnel, base); err != nil {
		t.Fatal(err)
	}
	base.MatchHostname.String = "other.example.test"
	if err := validateEffectiveRouteCandidate(tunnel, base); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("foreign managed hostname error=%v", err)
	}
}

func TestTLSRouteCreateUsesTheManagedEndpointNotTheCustomerURLTheClientSaw(t *testing.T) {
	tunnel := dbsqlc.Tunnel{AccessMode: AccessPublic, StableEndpoint: "https://Managed.example.test"}
	input := RouteRecord{Protocol: "tls", MatchType: "managed", Hostname: sql.NullString{String: "customer.example.test", Valid: true}}
	got := serverOwnedHostname(tunnel, input)
	if got.String != "managed.example.test" {
		t.Fatalf("hostname=%q, want the managed endpoint host", got.String)
	}
	candidate := routeCandidate(RouteRecord{Protocol: "tls", MatchType: "managed", Hostname: got, Origin: RouteOriginRequest{Scheme: "tcp"}})
	candidate.TlsVerification = "not_applicable"
	if err := validateEffectiveRouteCandidate(tunnel, candidate); err != nil {
		t.Fatal(err)
	}
	input.Protocol = "tcp"
	input.Hostname = sql.NullString{}
	if got := serverOwnedHostname(tunnel, input); got.String != "managed.example.test" {
		t.Fatalf("TCP hostname=%q, want the managed endpoint host", got.String)
	}
	input.Protocol = "http"
	input.Hostname = sql.NullString{String: "customer.example.test", Valid: true}
	if got := serverOwnedHostname(tunnel, input); got.String != "customer.example.test" {
		t.Fatalf("HTTP hostname changed to %q", got.String)
	}
}

func TestPublicTCPRouteMayLeaveTheHostnameToTheServer(t *testing.T) {
	tcp := RouteCreateRequest{Name: "db", Protocol: "tcp", MatchType: "managed_exact", Origin: RouteOriginRequest{Scheme: "tcp", Address: "127.0.0.1:5432"}}
	if _, err := normalizeRouteCreate(tcp); err != nil {
		t.Fatal(err)
	}
	tcp.Protocol = "tls"
	if _, err := normalizeRouteCreate(tcp); err != nil {
		t.Fatalf("TLS without hostname error=%v", err)
	}
	tcp.MatchType = "exact"
	if _, err := normalizeRouteCreate(tcp); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("TLS with an exact match and no hostname error=%v", err)
	}
}

func TestPublicHTTPRouteRejectsCatchAll(t *testing.T) {
	route := dbsqlc.TunnelRoute{Protocol: "http", MatchType: "catch_all", OriginScheme: "http", TlsVerification: "not_applicable", ProxyProtocol: "off"}
	if err := validateEffectiveRouteCandidate(dbsqlc.Tunnel{AccessMode: AccessPublic}, route); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("public catch-all HTTP route error=%v, want invalid input", err)
	}
	if err := validateEffectiveRouteCandidate(dbsqlc.Tunnel{AccessMode: AccessPrivate}, route); err != nil {
		t.Fatalf("private catch-all HTTP route error=%v", err)
	}
	route.MatchType = "exact"
	route.MatchHostname = sql.NullString{String: "app.example.test", Valid: true}
	if err := validateEffectiveRouteCandidate(dbsqlc.Tunnel{AccessMode: AccessPublic}, route); err != nil {
		t.Fatalf("public exact HTTP route error=%v", err)
	}
}

func TestResourceServicePublicTCPAllocatesListenerIdentity(t *testing.T) {
	repo := &fakeResourceRepository{}
	service := resourceServiceForTest(t, repo)
	hostname := "11111111-1111-4111-8111-111111111111.tunnels.example.test"
	_, err := service.CreateRoute(context.Background(), testRequest(false), "tun_1", RouteCreateRequest{
		Name: "database", Protocol: "tcp", MatchType: "managed_exact", Hostname: hostname,
		Origin:   RouteOriginRequest{Scheme: "tcp", Address: "127.0.0.1:5432"},
		Mutation: ResourceMutationInput{IdempotencyKey: "route_tcp_1", RequestHash: testHash()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if repo.createRoute.Protocol != "tcp" || repo.createRoute.MatchType != "managed" || repo.createRoute.Hostname.String != hostname || repo.createRoute.PublicTCPListenerID == "" || repo.createRoute.PublicTCPPortMin != edgeports.PublicTCPMin || repo.createRoute.PublicTCPPortMax != edgeports.PublicTCPMax {
		t.Fatalf("public TCP route projection = %+v", repo.createRoute)
	}
	row := resourceRoute("route_tcp_1", "tcp", "managed")
	row.MatchHostname = sql.NullString{String: hostname, Valid: true}
	row.OriginScheme, row.OriginAddress = "tcp", "127.0.0.1:5432"
	row.PublicTcpListenerID = sql.NullString{String: "listener_1", Valid: true}
	row.PublicTcpPort = sql.NullInt32{Int32: 24000, Valid: true}
	view := routeView(row)
	if view.PublicTCPListenerID != "listener_1" || view.PublicTCPPort != 24000 {
		t.Fatalf("route view = %+v", view)
	}
}

func TestResourceServicePatchCarriesFullOriginTLSAndLimitProjection(t *testing.T) {
	repo := &fakeResourceRepository{}
	service := resourceServiceForTest(t, repo)
	name, protocol, priority := "renamed", "http", int32(7)
	connect, idle, streams := int32(500), int32(2500), int32(64)
	serverName, caReference, mtlsReference := "backend.example.test", testOriginCA, "keychain://paperboat/origins/rte_1/client"
	result, err := service.PatchRoute(context.Background(), testRequest(false), "tun_1", "rte_1", RoutePatchRequest{
		Name: &name, Protocol: &protocol, Priority: &priority, ConnectTimeoutMS: &connect, IdleTimeoutMS: &idle, MaxConcurrentStreams: &streams,
		Origin:   &RouteOriginRequest{Scheme: "https", Address: "backend.example.test:443", PreserveHost: false, HostOverride: resourceStringPtr("origin.example.test"), TLS: &RouteTLSRequest{Verification: "custom_ca", ServerName: &serverName, CA: &caReference, ClientCredentialReference: &mtlsReference}},
		Mutation: ResourceMutationInput{ExpectedGeneration: 2, IdempotencyKey: "route_patch_1", RequestHash: testHash()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !repo.patchRoute.NameSet || !repo.patchRoute.ProtocolSet || !repo.patchRoute.PrioritySet || !repo.patchRoute.OriginSet || !repo.patchRoute.ConnectTimeoutSet || !repo.patchRoute.IdleTimeoutSet || !repo.patchRoute.MaxStreamsSet {
		t.Fatalf("patch presence flags = %+v", repo.patchRoute)
	}
	origin := repo.patchRoute.Origin
	if origin.Scheme != "https" || origin.PreserveHost || origin.HostOverride == nil || *origin.HostOverride != "origin.example.test" || origin.TLS == nil || origin.TLS.Verification != "custom_ca" || origin.TLS.ServerName == nil || *origin.TLS.ServerName != serverName || origin.TLS.CA == nil || origin.TLS.ClientCredentialReference == nil {
		t.Fatalf("full origin projection = %+v", origin)
	}
	if repo.patchRoute.ConnectTimeoutMS != connect || repo.patchRoute.IdleTimeoutMS != idle || repo.patchRoute.MaxConcurrentStreams != streams || result.Operation.State != "running" {
		t.Fatalf("patch projection = %+v operation=%+v", repo.patchRoute, result.Operation)
	}
}

func TestRouteTLSValidationKeepsVerificationAndCredentialReferencesCoherent(t *testing.T) {
	ca := testOriginCA
	client := "keychain://paperboat/origins/client_01"
	plainPath := "/etc/paperboat/origin-ca.pem"
	pem := "-----BEGIN CERTIFICATE-----"
	pin := "sha256:" + strings.Repeat("ab", 32)
	badPin := "sha256:" + strings.Repeat("AB", 32)
	for _, test := range []struct {
		name    string
		value   RouteTLSRequest
		wantErr bool
	}{
		{name: "system", value: RouteTLSRequest{Verification: "system"}},
		{name: "system mTLS", value: RouteTLSRequest{Verification: "system", ClientCredentialReference: &client}},
		{name: "custom CA and mTLS", value: RouteTLSRequest{Verification: "custom_ca", CA: &ca, ClientCredentialReference: &client}},
		{name: "insecure explicit", value: RouteTLSRequest{Verification: "insecure"}},
		{name: "pinned", value: RouteTLSRequest{Verification: "pinned", Pin: &pin}},
		{name: "pinned without pin", value: RouteTLSRequest{Verification: "pinned"}, wantErr: true},
		{name: "pin on system", value: RouteTLSRequest{Verification: "system", Pin: &pin}, wantErr: true},
		{name: "pin not lowercase sha256", value: RouteTLSRequest{Verification: "pinned", Pin: &badPin}, wantErr: true},
		{name: "old development name", value: RouteTLSRequest{Verification: "insecure_development"}, wantErr: true},
		{name: "custom CA missing reference", value: RouteTLSRequest{Verification: "custom_ca"}, wantErr: true},
		{name: "system with irrelevant CA", value: RouteTLSRequest{Verification: "system", CA: &ca}, wantErr: true},
		{name: "insecure with irrelevant CA", value: RouteTLSRequest{Verification: "insecure", CA: &ca}, wantErr: true},
		{name: "a path instead of the CA", value: RouteTLSRequest{Verification: "custom_ca", CA: &plainPath}, wantErr: true},
		{name: "PEM that is not a certificate", value: RouteTLSRequest{Verification: "custom_ca", CA: &pem}, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validateRouteTLS(test.value)
			if test.wantErr != (err != nil) {
				t.Fatalf("validateRouteTLS() error=%v wantErr=%t", err, test.wantErr)
			}
		})
	}
}

func TestRouteAuditMetadataMarksInsecureWithoutSecretReferences(t *testing.T) {
	route := dbsqlc.TunnelRoute{Generation: 4, Protocol: "http", OriginScheme: "https", TlsVerification: "insecure", DesiredState: "active", CaReference: sql.NullString{String: "keychain://paperboat/origins/secret", Valid: true}}
	metadata := routeAuditMetadata(route)
	if metadata["origin_tls_insecure"] != true || metadata["origin_tls_verification"] != "insecure" {
		t.Fatalf("metadata=%v", metadata)
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "keychain") || !strings.Contains(routeAuditMessage("route updated", route), "warning") {
		t.Fatalf("unsafe audit projection metadata=%s message=%q", encoded, routeAuditMessage("route updated", route))
	}
}

// A route's JSON carries the public CA it trusts and the mTLS identity only as an opaque reference:
// never a private key or resolved client certificate.
func TestRouteJSONCarriesThePublicCAAndOnlyAnOpaqueClientReference(t *testing.T) {
	row := resourceRoute("rte_tls", "http", "managed")
	row.OriginScheme = "https"
	row.TlsVerification = "custom_ca"
	row.TlsServerName = sql.NullString{String: "origin.example.test", Valid: true}
	row.TlsCa = sql.NullString{String: testOriginCA, Valid: true}
	row.MtlsCredentialReference = sql.NullString{String: "keychain://paperboat/origins/rte_tls/client", Valid: true}
	encoded, err := json.Marshal(routeView(row))
	if err != nil {
		t.Fatal(err)
	}
	var view struct {
		Origin struct {
			TLS struct {
				CA     string `json:"ca_pem"`
				Client string `json:"client_credential_reference"`
			} `json:"tls"`
		} `json:"origin"`
	}
	if err := json.Unmarshal(encoded, &view); err != nil || view.Origin.TLS.CA != testOriginCA || view.Origin.TLS.Client != row.MtlsCredentialReference.String {
		t.Fatalf("route JSON TLS = %+v, %v", view.Origin.TLS, err)
	}
	for _, forbidden := range []string{"BEGIN PRIVATE KEY", "private_key_pem", "certificate_pem", "bearer"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("route JSON contains secret marker %q: %s", forbidden, encoded)
		}
	}
}

func TestResourceServiceListCursorsAreScopedAndTailBounded(t *testing.T) {
	repo := &fakeResourceRepository{listRoutes: []dbsqlc.TunnelRoute{resourceRoute("rte_1", "http", "managed"), resourceRoute("rte_2", "http", "managed")}}
	repo.listRoutes[1].CreatedAt = testNow.Add(-2 * time.Minute)
	service := resourceServiceForTest(t, repo)
	page, err := service.ListRoutes(context.Background(), testRequest(false), "tun_1", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.NextCursor == "" || repo.listRoutesLimit != 2 || repo.listRoutesAccount != "acct_1" || repo.listRoutesTunnel != "tun_1" {
		t.Fatalf("bounded first page = %+v repo=%+v", page, repo)
	}
	otherAccount := testRequest(false)
	otherAccount.Actor.AccountID = "acct_2"
	if _, err := service.ListRoutes(context.Background(), otherAccount, "tun_1", page.NextCursor, 1); !errors.Is(err, previewtunnelapi.ErrInvalidCursor) {
		t.Fatalf("cross-account cursor error = %v", err)
	}
	repo.listRoutes = repo.listRoutes[:1]
	page, err = service.ListRoutes(context.Background(), testRequest(false), "tun_1", "", 1)
	if err != nil || page.NextCursor != "" {
		t.Fatalf("tail page = %+v, %v", page, err)
	}

}

func TestResourceServicePublicTCPDomainUsesDNSWithoutHTTPTLS(t *testing.T) {
	route := resourceRoute("rte_1", "tcp", "managed")
	route.PublicTcpListenerID = sql.NullString{String: "listener_1", Valid: true}
	route.PublicTcpPort = sql.NullInt32{Int32: 25432, Valid: true}
	domain := resourceDomain("dom_1", "db.example.test", "verified", "clear")
	domain.CertificateStrategy = "none"
	domain.CertificateState = "not_applicable"
	repo := &fakeResourceRepository{route: route, domain: domain}
	service := resourceServiceForTest(t, repo)

	_, err := service.CreateDomain(context.Background(), testRequest(false), "tun_1", DomainCreateRequest{
		Hostname: "db.example.test", RouteID: "rte_1", Mutation: ResourceMutationInput{IdempotencyKey: "tcp-domain", RequestHash: testHash()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if repo.createDomain.CertificateStrategy != "none" {
		t.Fatalf("TCP certificate strategy = %q", repo.createDomain.CertificateStrategy)
	}

	if _, err := service.CreateDomain(context.Background(), testRequest(false), "tun_1", DomainCreateRequest{
		Hostname: "db2.example.test", RouteID: "rte_1", CertificateStrategy: "managed", Mutation: ResourceMutationInput{IdempotencyKey: "tcp-domain-managed", RequestHash: testHash()},
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("managed HTTP certificate on TCP route error = %v", err)
	}
}

func resourceLog(sequence int64, message, correlation string, preview bool) dbsqlc.TunnelLogEntry {
	entry := dbsqlc.TunnelLogEntry{ID: fmt.Sprintf("log_%d", sequence), AccountID: "acct_1", Level: "info", Component: "control", Code: "route_updated", Message: message, Metadata: []byte(`{"attempt":2,"nested":{"state":"ready"}}`), CorrelationID: correlation, OccurredAt: testNow, CursorSequence: sql.NullInt64{Int64: sequence, Valid: true}}
	if preview {
		entry.PreviewID = sql.NullString{String: "pre_1", Valid: true}
	} else {
		entry.TunnelID = sql.NullString{String: "tun_1", Valid: true}
	}
	return entry
}

func TestResourceServiceLogsAreBoundedResumableAndRedacted(t *testing.T) {
	repo := &fakeResourceRepository{tunnelLogs: []dbsqlc.ListTunnelLogsV1Row{{ID: "log_1", AccountID: "acct_1", TunnelID: sql.NullString{String: "tun_1", Valid: true}, Level: "info", Component: "control", Code: "route_updated", Message: "route persisted", Metadata: []byte(`{"attempt":2,"nested":{"state":"ready"}}`), CorrelationID: "corr_1", OccurredAt: testNow, CursorSequence: sql.NullInt64{Int64: 3, Valid: true}}}}
	service := resourceServiceForTest(t, repo)
	page, err := service.ListTunnelLogs(context.Background(), testRequest(false), "tun_1", "", 2)
	if err != nil || len(page.Items) != 1 || page.NextCursor != "" || repo.lastLogAccount != "acct_1" || repo.lastLogScope != "tun_1" || repo.lastLogLimit != 3 {
		t.Fatalf("tail tunnel logs = %+v repo=%+v err=%v", page, repo, err)
	}
	if page.Items[0].Metadata["attempt"] != json.Number("2") || page.Items[0].Cursor != "3" {
		t.Fatalf("safe log projection = %+v", page.Items[0])
	}
	repo.previewLogs = []dbsqlc.TunnelLogEntry{resourceLog(8, "preview ready", "corr_2", true)}
	previewRequest := testRequest(false)
	previewRequest.Actor.Scopes = append(previewRequest.Actor.Scopes, "previews:read")
	previewPage, err := service.ListPreviewLogs(context.Background(), previewRequest, "pre_1", "", 1)
	if err != nil || len(previewPage.Items) != 1 || previewPage.NextCursor != "" || repo.lastLogScope != "pre_1" {
		t.Fatalf("preview logs = %+v repo=%+v err=%v", previewPage, repo, err)
	}
	for _, message := range []string{"origin failed: https://user:pass@example.test", "request failed: Bearer abc", "BEGIN PRIVATE KEY"} {
		repo.tunnelLogs[0].Message = message
		if _, err := service.ListTunnelLogs(context.Background(), testRequest(false), "tun_1", "", 1); !errors.Is(err, previewtunnelapi.ErrUnsafeMetadata) {
			t.Errorf("unsafe log %q error = %v", message, err)
		}
	}
}

func (f *fakeResourceRepository) ResolveManagementAccount(_ context.Context, actor, tunnel string) (string, bool, error) {
	if f.managementErr != nil {
		return "", false, f.managementErr
	}
	if f.managementOwner != "" {
		return f.managementOwner, f.managementShared, nil
	}
	return actor, false, nil
}

// testOriginCA is a throwaway self-signed CA (P-256, no key kept) for custom_ca routes.
const testOriginCA = `-----BEGIN CERTIFICATE-----
MIIBlzCCAT2gAwIBAgIUIdrtpT9Luhwjt1J+UGY/rppiAWwwCgYIKoZIzj0EAwIw
ITEfMB0GA1UEAwwWRXhhbXBsZSBUZXN0IE9yaWdpbiBDQTAeFw0yNjExMTExNDM0
MjFaFw0zNjExMDgxNDM0MjFaMCExHzAdBgNVBAMMFkV4YW1wbGUgVGVzdCBPcmln
aW4gQ0EwWTATBgcqhkjOPQIBBggqhkjOPQMBBwNCAATC1VEEKvJelrhjIkBs0Bxg
LdYjcJ4950vYMBAFWsVhVc1p2XeTtuHn7Zkk28fm0IxGYqM2vn2y4pwFIX+WxtxK
o1MwUTAdBgNVHQ4EFgQUl35hczJPXBz4QIjMgSm1Y87MIdUwHwYDVR0jBBgwFoAU
l35hczJPXBz4QIjMgSm1Y87MIdUwDwYDVR0TAQH/BAUwAwEB/zAKBggqhkjOPQQD
AgNIADBFAiEAvTVH1jZGj+VY1uTmZHvXen/x/gXT3CtGjWVraatH4H4CIGpr/0YE
cmzbAqwChtlkH/qpOVhGLFYWJMHz90AjSyGz
-----END CERTIFICATE-----
`

func (f *fakeResourceRepository) VerifiedWorkspaceDomains(_ context.Context, ids []string) (map[string]bool, error) {
	verified := make(map[string]bool, len(ids))
	for _, id := range ids {
		verified[id] = true
	}
	return verified, nil
}
